package profit

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// RevenueRow is the unfiltered downstream spend for one business day, group and user.
// An empty GroupID means the log had no group; nil Amount means spend is unknown.
type RevenueRow struct {
	Day, GroupID, GroupName, UserID string
	Amount                          *string
}

const (
	revenueTimeout = 10 * time.Second
	maxRevenueRows = 100_000
)

var (
	errRevenueDSN   = errors.New("invalid downstream PostgreSQL configuration")
	errRevenueRange = errors.New("invalid downstream revenue time range")
	errRevenueRead  = errors.New("unable to read downstream revenue")
	errRevenueLimit = errors.New("downstream revenue row limit exceeded")
)

// The range predicate stays on the indexed timestamptz column. Aggregate before
// joining labels, retaining every group/user combination and any NULL costs.
const revenueQuery = `
WITH spend AS (
    SELECT (ul.created_at AT TIME ZONE $3::text)::date AS day,
           ul.group_id, ul.user_id,
           CASE WHEN count(*) = count(ul.actual_cost) THEN sum(ul.actual_cost)::text END AS amount
      FROM public.usage_logs AS ul
     WHERE ul.created_at >= $1::timestamptz AND ul.created_at < $2::timestamptz
     GROUP BY 1, ul.group_id, ul.user_id
     LIMIT $4::integer
)
SELECT to_char(spend.day, 'YYYY-MM-DD'), coalesce(spend.group_id::text, ''),
       coalesce(g.name, ''), spend.user_id::text, spend.amount
  FROM spend
  LEFT JOIN public.groups AS g ON g.id = spend.group_id`

// LoadRevenue fetches downstream actual_cost over a half-open range. Connection
// details and PostgreSQL error text never leave this boundary.
func LoadRevenue(ctx context.Context, dsn string, start, endExclusive time.Time, loc *time.Location) ([]RevenueRow, error) {
	if loc == nil || !start.Before(endExclusive) {
		return nil, errRevenueRange
	}
	config, err := revenueConnConfig(dsn)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, revenueTimeout)
	defer cancel()
	db := stdlib.OpenDB(*config)
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, errRevenueRead
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, revenueQuery, start.UTC(), endExclusive.UTC(), loc.String(), maxRevenueRows+1)
	if err != nil {
		return nil, errRevenueRead
	}
	defer rows.Close()
	result := make([]RevenueRow, 0)
	for rows.Next() {
		if len(result) == maxRevenueRows {
			return nil, errRevenueLimit
		}
		var row RevenueRow
		if err := rows.Scan(&row.Day, &row.GroupID, &row.GroupName, &row.UserID, &row.Amount); err != nil {
			return nil, errRevenueRead
		}
		result = append(result, row)
	}
	if rows.Err() != nil || tx.Commit() != nil {
		return nil, errRevenueRead
	}
	return result, nil
}

// ValidateDSN checks the downstream URL without touching the network or reading
// driver configuration files. Only sslmode and connect_timeout may be supplied.
func ValidateDSN(dsn string) bool {
	_, ok := parseRevenueURL(dsn)
	return ok
}

func parseRevenueURL(dsn string) (*url.URL, bool) {
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
		strings.Contains(dsn, "#") || u.User == nil || !validRevenueHost(u.Hostname()) || strings.HasSuffix(u.Host, ":") {
		return nil, false
	}
	database := strings.TrimPrefix(u.Path, "/")
	password, _ := u.User.Password()
	if !validRevenuePart(u.User.Username()) || !validRevenuePart(database) ||
		strings.ContainsAny(database, "/\\") || strings.ContainsRune(password, 0) {
		return nil, false
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	portNum, err := strconv.ParseUint(port, 10, 16)
	if err != nil || portNum == 0 {
		return nil, false
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, false
	}
	for key, values := range query {
		if len(values) != 1 {
			return nil, false
		}
		switch key {
		case "sslmode":
			switch values[0] {
			case "disable", "require", "verify-ca", "verify-full":
			default:
				return nil, false
			}
		case "connect_timeout":
			seconds, err := strconv.ParseUint(values[0], 10, 8)
			if err != nil || seconds < 1 || seconds > 10 {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	u.RawQuery = query.Encode()
	return u, true
}

func validRevenuePart(s string) bool {
	return strings.TrimSpace(s) != "" && !strings.ContainsRune(s, 0)
}

func validRevenueHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == ""
	}
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if len(label) == 0 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}

func revenueConnConfig(dsn string) (*pgx.ConnConfig, error) {
	u, ok := parseRevenueURL(dsn)
	// pgx processes PGSERVICE before it returns the config, so clearing its
	// effects afterwards is insufficient. Refuse it without changing process env.
	if !ok || os.Getenv("PGSERVICE") != "" {
		return nil, errRevenueDSN
	}
	q := u.Query()
	if !q.Has("sslmode") {
		q.Set("sslmode", "verify-full")
	}
	if !q.Has("connect_timeout") {
		q.Set("connect_timeout", "5")
	}
	q.Set("port", u.Port())
	if q.Get("port") == "" {
		q.Set("port", "5432")
	}
	password, _ := u.User.Password()
	q.Set("password", password)
	// Override pgx environment defaults that could otherwise read files or
	// change connection behavior. Only internally chosen values are used here.
	for _, name := range []string{"passfile", "sslkey", "sslcert", "sslrootcert", "sslpassword"} {
		q.Set(name, "")
	}
	q.Set("sslsni", "1")
	q.Set("sslnegotiation", "postgres")
	q.Set("target_session_attrs", "any")
	u.RawQuery = q.Encode()
	config, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, errRevenueDSN
	}
	config.RuntimeParams = map[string]string{
		"application_name":  "modelharbor_profit",
		"search_path":       "pg_catalog",
		"statement_timeout": "9000",
	}
	return config, nil
}
