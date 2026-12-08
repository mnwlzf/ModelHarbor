package persistence

import (
	"context"
	"database/sql"
	"time"
)

// KeySourceToken is one upstream key in the source tree, with the size of the
// model catalog discovery has stored for it. The two counts come from one
// aggregate query: the issuance dialog needs them for every key at once, and a
// per-key query turned opening that dialog into an N+1 storm.
type KeySourceToken struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	HasKey  bool   `json:"hasKey"`
	// Models is how many models discovery has stored for this key;
	// AvailableModels is how many of them the operator left enabled and the last
	// discovery still reported upstream.
	Models          int `json:"models"`
	AvailableModels int `json:"availableModels"`
}

// KeySourceAccount groups the keys of one account.
type KeySourceAccount struct {
	ID      int64            `json:"id"`
	Name    string           `json:"name"`
	Enabled bool             `json:"enabled"`
	Tokens  []KeySourceToken `json:"tokens"`
}

// KeySourceSite is the root of the source tree: site -> account -> upstream key.
type KeySourceSite struct {
	ID       int64              `json:"id"`
	Name     string             `json:"name"`
	Enabled  bool               `json:"enabled"`
	Platform string             `json:"platform"`
	Accounts []KeySourceAccount `json:"accounts"`
}

// KeySources returns the whole site/account/key tree in one read, ordered by
// identity so a client can render it without sorting. Empty sites and accounts
// stay in the tree: an operator looking for where to pick a key has to see a site
// that has no account yet, not have it silently omitted.
func (s *Store) KeySources(ctx context.Context) ([]KeySourceSite, error) {
	rows, err := s.DB.QueryContext(ctx, `
SELECT s.id,s.name,s.platform,s.enabled,
       a.id,a.name,a.enabled,
       t.id,t.name,t.enabled,t.credential<>'',
       COALESCE(counts.total,0),COALESCE(counts.usable,0)
FROM sites s
LEFT JOIN accounts a ON a.site_id=s.id
LEFT JOIN account_tokens t ON t.account_id=a.id
LEFT JOIN (
    SELECT token_id,COUNT(*) AS total,
           SUM(CASE WHEN enabled=1 AND available=1 THEN 1 ELSE 0 END) AS usable
    FROM token_models GROUP BY token_id
) counts ON counts.token_id=t.id
ORDER BY s.id,a.id,t.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sites := []KeySourceSite{}
	siteIndex := map[int64]int{}
	accountIndex := map[int64]int{}
	for rows.Next() {
		var (
			siteID               int64
			siteName, platform   string
			siteEnabled          bool
			accountID            sql.NullInt64
			accountName          sql.NullString
			accountEnabled       sql.NullBool
			tokenID              sql.NullInt64
			tokenName            sql.NullString
			tokenEnabled, hasKey sql.NullBool
			models, available    int
		)
		if err = rows.Scan(&siteID, &siteName, &platform, &siteEnabled,
			&accountID, &accountName, &accountEnabled,
			&tokenID, &tokenName, &tokenEnabled, &hasKey,
			&models, &available); err != nil {
			return nil, err
		}
		index, seen := siteIndex[siteID]
		if !seen {
			sites = append(sites, KeySourceSite{ID: siteID, Name: siteName, Platform: platform, Enabled: siteEnabled, Accounts: []KeySourceAccount{}})
			index = len(sites) - 1
			siteIndex[siteID] = index
		}
		if !accountID.Valid {
			continue
		}
		site := &sites[index]
		account, seenAccount := accountIndex[accountID.Int64]
		if !seenAccount {
			site.Accounts = append(site.Accounts, KeySourceAccount{ID: accountID.Int64, Name: accountName.String, Enabled: accountEnabled.Bool, Tokens: []KeySourceToken{}})
			account = len(site.Accounts) - 1
			accountIndex[accountID.Int64] = account
		}
		if !tokenID.Valid {
			continue
		}
		site.Accounts[account].Tokens = append(site.Accounts[account].Tokens, KeySourceToken{
			ID: tokenID.Int64, Name: tokenName.String, Enabled: tokenEnabled.Bool, HasKey: hasKey.Bool,
			Models: models, AvailableModels: available,
		})
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return sites, nil
}

// DownstreamKeyLastUsed reports, per client key, when it was last used. The
// answer comes from a single aggregate over the request log; a per-row subquery
// made the list page scale with the size of the history.
func (s *Store) DownstreamKeyLastUsed(ctx context.Context) (map[int64]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT key_id,MAX(started_at) FROM proxy_requests GROUP BY key_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	lastUsed := map[int64]string{}
	for rows.Next() {
		var id int64
		var raw string
		if err = rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		lastUsed[id] = canonicalTimestamp(raw)
	}
	return lastUsed, rows.Err()
}

// canonicalTimestamp renders a stored request timestamp as RFC3339, which is what
// the list surface promises. An unparsable value is passed through instead of
// being dropped: the operator can still see that something was recorded.
func canonicalTimestamp(raw string) string {
	if raw == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	return raw
}
