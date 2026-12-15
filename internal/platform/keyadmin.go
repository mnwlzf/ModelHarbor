// 本文件实现 Sub2API 上游 Key 的有限写回：创建、更新、删除与写前身份校验
// （FR-UP-026/027/033/042）。
//
// 契约见 docs/plan-m4.md §4：
//   - 写上游前先读 `/api/v1/keys/{id}` 并用本地调用密钥做常量时间身份比对；
//   - 只发送显式请求的字段，保留 IP 黑白名单、滚动窗口、分组等未支持字段（FR-UP-033）；
//   - 401/403 区分"凭证失效"与"无权限"；404/删除 409 表示 Key 已不存在（本地可继续删除）；
//   - 错误不携带凭证、完整 URL 与上游响应正文（NFR-SEC-010）。
package platform

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

var (
	// ErrKeyGone 表示上游 Key 已不存在（404 或删除时的 409），本地可继续完成删除。
	ErrKeyGone = errors.New("upstream key no longer exists")
	// ErrManagementForbidden 表示管理凭证有效但上游用户无权执行该操作（HTTP 403）。
	ErrManagementForbidden = errors.New("upstream management permission denied")
)

// CreatedKey 是上游新建调用 Key 的身份（ID + 一次性完整密钥）。
type CreatedKey struct {
	ID     int64
	Secret string
}

// KeyPatch 是部分更新：nil 字段不下发，保留无关上游设置。
type KeyPatch struct {
	Name      *string
	Status    *string
	Quota     *float64
	ExpiresAt *string
}

// validate 校验并规范化补丁（名称去首尾空白后写回指针）。
// 指针接收者必须保留：调用方随后用同一补丁生成 payload，规范化结果才能生效。
func (p *KeyPatch) validate() error {
	if p.Name == nil && p.Status == nil && p.Quota == nil && p.ExpiresAt == nil {
		return errors.New("未请求任何 Key 修改")
	}
	if p.Name != nil {
		name := strings.TrimSpace(*p.Name)
		if !validManagementKeyName(name) {
			return errors.New("Key 名称非法")
		}
		p.Name = &name
	}
	// 写回只支持启停两态；未知状态值可能导致上游进入本地无法解释的状态。
	if p.Status != nil && *p.Status != "active" && *p.Status != "inactive" {
		return errors.New("Key 状态非法")
	}
	if p.Quota != nil && (!finite(*p.Quota) || *p.Quota < 0 || *p.Quota > 1e9) {
		return errors.New("Key 配额非法")
	}
	// 空串表示清除到期时间；非空必须是 RFC3339。
	if p.ExpiresAt != nil && *p.ExpiresAt != "" {
		if _, err := time.Parse(time.RFC3339, *p.ExpiresAt); err != nil {
			return errors.New("Key 到期时间非法")
		}
	}
	return nil
}

// payload 只包含非 nil 字段（ExpiresAt 为空串时下发 "" 表示清除）。
func (p KeyPatch) payload() map[string]any {
	body := make(map[string]any, 4)
	if p.Name != nil {
		body["name"] = *p.Name
	}
	if p.Status != nil {
		body["status"] = *p.Status
	}
	if p.Quota != nil {
		body["quota"] = *p.Quota
	}
	if p.ExpiresAt != nil {
		body["expires_at"] = *p.ExpiresAt
	}
	return body
}

// VerifySub2APIKeyIdentity 在写上游前校验 Key 身份（FR-UP-027）：
// 读取 `/api/v1/keys/{id}`，要求返回的 id 等于本地 upstreamID，且 key 与本地调用密钥常量时间相等。
// 数字 ID 本身不足以证明归属（换绑后可能复用编号）。
func VerifySub2APIKeyIdentity(ctx context.Context, site domain.Site, access string, upstreamID int64, secret string) error {
	if upstreamID <= 0 {
		return errors.New("上游 Key 编号非法")
	}
	data, err := sub2apiKeyRequest(ctx, site, access, http.MethodGet, keyPath(upstreamID), nil)
	if err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return errors.New("上游 Key 身份不匹配")
	}
	var detail struct {
		ID  int64  `json:"id"`
		Key string `json:"key"`
	}
	if err := json.Unmarshal(trimmed, &detail); err != nil ||
		detail.ID != upstreamID || secret == "" ||
		subtle.ConstantTimeCompare([]byte(detail.Key), []byte(secret)) != 1 {
		return errors.New("上游 Key 身份不匹配")
	}
	return nil
}

// CreateSub2APIKey 在上游创建绑定分组的调用 Key（FR-UP-026）：
// `POST /api/v1/keys` `{name, group_id}`；校验返回 id>0 与完整密钥。
func CreateSub2APIKey(ctx context.Context, site domain.Site, access, name string, groupID int64) (CreatedKey, error) {
	created := CreatedKey{}
	name = strings.TrimSpace(name)
	if groupID <= 0 || !validManagementKeyName(name) {
		return created, errors.New("Key 创建请求非法")
	}
	data, err := sub2apiKeyRequest(ctx, site, access, http.MethodPost, "/api/v1/keys",
		map[string]any{"name": name, "group_id": groupID})
	if err != nil {
		return created, err
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return created, errors.New("上游未确认创建的 Key")
	}
	var body struct {
		ID  int64  `json:"id"`
		Key string `json:"key"`
	}
	if err := json.Unmarshal(trimmed, &body); err != nil || body.ID <= 0 || !validManagementSecret(body.Key) {
		return created, errors.New("上游未确认创建的 Key")
	}
	created.ID = body.ID
	created.Secret = body.Key
	return created, nil
}

// UpdateSub2APIKey 有限更新上游 Key（改名/配额/到期/启停；FR-UP-027/033）：
// `PUT /api/v1/keys/{id}`，只发送非 nil 字段。
func UpdateSub2APIKey(ctx context.Context, site domain.Site, access string, upstreamID int64, patch KeyPatch) error {
	if upstreamID <= 0 {
		return errors.New("上游 Key 编号非法")
	}
	if err := patch.validate(); err != nil {
		return err
	}
	_, err := sub2apiKeyRequest(ctx, site, access, http.MethodPut, keyPath(upstreamID), patch.payload())
	return err
}

// DeleteSub2APIKey 删除上游 Key（FR-UP-027）：
// `DELETE /api/v1/keys/{id}`；404 或 409 映射为 ErrKeyGone，调用方可继续删除本地记录。
func DeleteSub2APIKey(ctx context.Context, site domain.Site, access string, upstreamID int64) error {
	if upstreamID <= 0 {
		return errors.New("上游 Key 编号非法")
	}
	_, err := sub2apiKeyRequest(ctx, site, access, http.MethodDelete, keyPath(upstreamID), nil)
	return err
}

// keyPath 返回单个上游 Key 的管理路径。
func keyPath(upstreamID int64) string {
	return "/api/v1/keys/" + strconv.FormatInt(upstreamID, 10)
}

// sub2apiKeyRequest 发送一次上游 Key 管理请求并校验 `{code:0}` 信封。
//
// 状态分类（FR-UP-027）：
//   - 401 → ErrManagementUnauthorized；403 → ErrManagementForbidden；
//   - 单 Key 路径 404 → ErrKeyGone；集合路径（`/api/v1/keys`）404 是接口不存在，不是 Key 消失；
//   - DELETE 409 → ErrKeyGone；其它 409 是一般冲突；
//   - 204 无响应体视为成功；200/201 要求 `code==0`（写操作以 code==0 确认，data 可为 null）；
//   - 其它状态 → 带状态码的一般错误。
func sub2apiKeyRequest(ctx context.Context, site domain.Site, access, method, path string, body map[string]any) (json.RawMessage, error) {
	if !ValidSessionSecret(access) {
		return nil, errors.New("管理凭证非法")
	}
	c, err := newManagementClient(site)
	if err != nil {
		return nil, errors.New("站点地址非法")
	}
	var rawBody []byte
	if body != nil {
		rawBody, err = json.Marshal(body)
		if err != nil {
			return nil, errors.New("Key 请求非法")
		}
	}
	status, raw, err := c.do(ctx, method, path, access, rawBody)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusUnauthorized:
		return nil, ErrManagementUnauthorized
	case http.StatusForbidden:
		return nil, ErrManagementForbidden
	case http.StatusNotFound:
		if strings.HasSuffix(strings.TrimRight(path, "/"), "/keys") {
			return nil, errors.New("上游 Key 接口不存在（HTTP 404）；请检查站点地址与版本")
		}
		return nil, ErrKeyGone
	case http.StatusConflict:
		if method == http.MethodDelete {
			return nil, ErrKeyGone
		}
		return nil, fmt.Errorf("上游 Key 请求被拒绝（HTTP %d）", status)
	case http.StatusNoContent:
		return nil, nil
	case http.StatusOK, http.StatusCreated:
		// 继续解析信封。
	default:
		return nil, fmt.Errorf("上游 Key 请求被拒绝（HTTP %d）", status)
	}
	var envelope struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Code == nil || *envelope.Code != 0 {
		return nil, errors.New("上游 Key 操作未得到确认")
	}
	return envelope.Data, nil
}
