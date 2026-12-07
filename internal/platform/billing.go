package platform

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"modelharbor/internal/jsonsafe"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

// InspectSub2APIBilling only accepts a management detail proven to belong to
// this exact invocation Key. Key quota presence/absence never determines mode.
func InspectSub2APIBilling(ctx context.Context, base, management, key string, upstreamID int64) (domain.TokenGatewaySettings, error) {
	return InspectSub2APIBillingForSite(ctx, domain.Site{BaseURL: base}, management, key, upstreamID)
}
func InspectSub2APIBillingForSite(ctx context.Context, site domain.Site, management, key string, upstreamID int64) (domain.TokenGatewaySettings, error) {
	base := site.BaseURL
	// 0 means "no cap"; keep the neutral default so inspection never tightens a
	// key's concurrency just by being unverified.
	v := domain.TokenGatewaySettings{BillingMode: "unknown", BillingSource: "sub2api_key_group", MaxAccountInflight: 0, MaxKeyInflight: 0, ValidUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	if upstreamID <= 0 {
		return v, fmt.Errorf("invalid upstream key id")
	}
	normalized, err := NormalizeURL(base)
	if err != nil {
		return v, fmt.Errorf("invalid site URL")
	}
	client := ManagementClient(site)
	defer client.CloseIdleConnections()
	fetch := func(path, credential string) ([]byte, error) {
		parsed, _ := url.Parse(normalized)
		parsed.Path = strings.TrimRight(parsed.Path, "/") + path
		req, err := http.NewRequestWithContext(ctx, "GET", parsed.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("billing request invalid")
		}
		req.Header.Set("Authorization", "Bearer "+credential)
		resp, err := diagnosticDo(client, req, "billing_inspection")
		if err != nil {
			return nil, fmt.Errorf("billing request unavailable")
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && strings.HasPrefix(path, "/api/v1/") {
			return nil, ErrManagementUnauthorized
		}
		if resp.StatusCode != 200 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16*1024))
			return nil, fmt.Errorf("billing metadata unavailable (HTTP %d)", resp.StatusCode)
		}
		reader := bufio.NewReader(io.LimitReader(resp.Body, 1024*1024+1))
		raw, err := io.ReadAll(reader)
		if err != nil || len(raw) > 1024*1024 {
			return nil, fmt.Errorf("billing metadata invalid")
		}
		return raw, nil
	}
	raw, err := fetch("/api/v1/keys/"+strconv.FormatInt(upstreamID, 10), management)
	if err != nil {
		return v, err
	}
	var envelope struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if jsonsafe.Unmarshal(raw, &envelope) != nil || envelope.Code != nil && *envelope.Code != 0 {
		return v, fmt.Errorf("billing metadata invalid")
	}
	var detail struct {
		ID      int64  `json:"id"`
		Key     string `json:"key"`
		GroupID *int64 `json:"group_id"`
		Group   *struct {
			ID               int64    `json:"id"`
			SubscriptionType string   `json:"subscription_type"`
			Rate             *float64 `json:"rate_multiplier"`
		} `json:"group"`
	}
	if jsonsafe.Unmarshal(envelope.Data, &detail) != nil || detail.ID != upstreamID || subtle.ConstantTimeCompare([]byte(detail.Key), []byte(key)) != 1 {
		return v, fmt.Errorf("upstream key identity not verified")
	}
	if detail.Group == nil || detail.GroupID == nil || detail.Group.ID != *detail.GroupID {
		return v, nil
	}
	v.GroupID = strconv.FormatInt(detail.Group.ID, 10)
	switch detail.Group.SubscriptionType {
	case "standard":
		v.BillingMode = "balance"
	case "subscription":
		v.BillingMode = "subscription"
	}
	valid := func(n *float64) bool {
		return n != nil && !math.IsNaN(*n) && !math.IsInf(*n, 0) && *n >= 0 && *n <= 100000
	}
	if valid(detail.Group.Rate) {
		v.GroupRate = detail.Group.Rate
	}
	// This optional endpoint supplies the effective rate, NOT the billing mode.
	if raw, err = fetch("/v1/sub2api/billing", key); err == nil {
		var bill struct {
			Object    string   `json:"object"`
			Version   int      `json:"schema_version"`
			Scope     string   `json:"billing_scope"`
			Effective *float64 `json:"effective_rate_multiplier"`
			Group     *float64 `json:"group_rate_multiplier"`
		}
		if jsonsafe.Unmarshal(raw, &bill) == nil && bill.Object == "sub2api.key_billing" && bill.Version == 1 && bill.Scope == "token" && valid(bill.Effective) {
			v.EffectiveRate = bill.Effective
			if valid(bill.Group) {
				v.GroupRate = bill.Group
			}
		}
	}
	return v, nil
}
