// Package qqbot provides an opt-in NapCat/OneBot v11 HTTP sending channel.
// It does not subscribe to messages or attach notifications to business events.
package qqbot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var ErrDisabled = errors.New("QQ sending channel is disabled")

// Sender is the business-facing interface. Calls are explicit and never retried:
// a timeout may occur after NapCat has already delivered the message.
type Sender interface {
	SendText(context.Context, Target, string) (Receipt, error)
}

type Target struct {
	Type string `json:"type"` // private or group
	ID   string `json:"id"`   // decimal QQ/group number, kept as text for JS clients
}

type Receipt struct {
	MessageID int64 `json:"messageId"`
}

type Account struct {
	UserID   int64  `json:"user_id"`
	Nickname string `json:"nickname"`
}

type Friend struct {
	UserID   int64  `json:"user_id"`
	Nickname string `json:"nickname"`
	Remark   string `json:"remark"`
}

type Group struct {
	GroupID        int64  `json:"group_id"`
	GroupName      string `json:"group_name"`
	MemberCount    int    `json:"member_count"`
	MaxMemberCount int    `json:"max_member_count"`
}

type Discovery struct {
	Account Account  `json:"account"`
	Friends []Friend `json:"friends"`
	Groups  []Group  `json:"groups"`
}

type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// New constructs a channel without contacting NapCat. An empty URL disables it.
// Local/LAN HTTP is supported; use HTTPS or a trusted network to protect tokens.
func New(baseURL, token string) (*Client, error) {
	baseURL = strings.TrimSpace(baseURL)
	if strings.ContainsAny(token, "\r\n") || len(token) > 8192 {
		return nil, errors.New("invalid NapCat access token")
	}
	if baseURL == "" {
		return &Client{}, nil
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return nil, errors.New("NapCat URL must be an HTTP(S) base URL without credentials, query or fragment")
	}
	return &Client{baseURL: strings.TrimRight(u.String(), "/"), token: token, http: &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (c *Client) Enabled() bool { return c != nil && c.baseURL != "" }

// Discover reads identity and available destinations only. It never sends messages
// and does not scan the network or try to locate/start a NapCat installation.
func (c *Client) Discover(ctx context.Context) (Discovery, error) {
	out := Discovery{Friends: []Friend{}, Groups: []Group{}}
	if err := c.call(ctx, "get_login_info", struct{}{}, &out.Account); err != nil {
		return Discovery{}, err
	}
	if out.Account.UserID <= 0 {
		return Discovery{}, errors.New("NapCat returned an invalid login identity")
	}
	if err := c.call(ctx, "get_friend_list", struct{}{}, &out.Friends); err != nil {
		return Discovery{}, err
	}
	if err := c.call(ctx, "get_group_list", struct{}{}, &out.Groups); err != nil {
		return Discovery{}, err
	}
	if out.Friends == nil {
		out.Friends = []Friend{}
	}
	if out.Groups == nil {
		out.Groups = []Group{}
	}
	return out, nil
}

// SendText sends plain text, not CQ code. No default recipients, broadcasts,
// automatic retries or business triggers are configured in this module.
func (c *Client) SendText(ctx context.Context, target Target, text string) (Receipt, error) {
	if !c.Enabled() {
		return Receipt{}, ErrDisabled
	}
	id, err := strconv.ParseInt(target.ID, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != target.ID {
		return Receipt{}, errors.New("target ID must be a positive decimal integer")
	}
	if strings.TrimSpace(text) == "" || len(text) > 16000 {
		return Receipt{}, errors.New("message must contain 1–16000 bytes of nonblank text")
	}
	payload := map[string]any{"message": text, "auto_escape": true}
	var action string
	switch target.Type {
	case "private":
		action = "send_private_msg"
		payload["user_id"] = id
	case "group":
		action = "send_group_msg"
		payload["group_id"] = id
	default:
		return Receipt{}, errors.New("target type must be private or group")
	}
	var data struct {
		MessageID *int64 `json:"message_id"`
	}
	if err := c.call(ctx, action, payload, &data); err != nil {
		return Receipt{}, err
	}
	if data.MessageID == nil {
		return Receipt{}, errors.New("NapCat response missing message_id; delivery outcome unknown, do not retry automatically")
	}
	return Receipt{MessageID: *data.MessageID}, nil
}

func (c *Client) call(ctx context.Context, action string, payload, out any) error {
	if !c.Enabled() {
		return ErrDisabled
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return errors.New("could not encode NapCat request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/"+action, bytes.NewReader(body))
	if err != nil {
		return errors.New("could not construct NapCat request")
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// Do not expose the configured address, token, message or upstream response.
		if ctx.Err() != nil {
			return fmt.Errorf("NapCat request canceled: %w", ctx.Err())
		}
		return errors.New("NapCat request failed or timed out; delivery outcome may be unknown")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("NapCat returned HTTP %d", resp.StatusCode)
	}
	const limit = 4 * 1024 * 1024
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit {
		return errors.New("NapCat response unreadable or exceeds 4 MiB")
	}
	var envelope struct {
		Status  string          `json:"status"`
		Retcode *int            `json:"retcode"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return errors.New("NapCat returned invalid JSON")
	}
	if envelope.Status != "ok" || envelope.Retcode == nil || *envelope.Retcode != 0 {
		// Upstream error messages can contain secrets or message content.
		return errors.New("NapCat action failed (status/retcode)")
	}
	if len(envelope.Data) == 0 || bytes.Equal(bytes.TrimSpace(envelope.Data), []byte("null")) {
		return errors.New("NapCat response missing data")
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return errors.New("NapCat returned invalid action data")
	}
	return nil
}
