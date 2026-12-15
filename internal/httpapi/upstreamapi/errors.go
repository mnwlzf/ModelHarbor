// 管理面错误码映射（docs/10 §5.1；docs/plan-m4.md §7）。
//
// 约定：
//   - 所有错误响应只输出稳定码与通用中文文案，不携带上游响应正文、URL 或凭证（NFR-SEC-010）；
//   - 同一语义在不同端点复用同一稳定码（如 management_session_required、upstream_sync_required）；
//   - 仓储/上游原始错误只进日志分类，不写进响应。
package upstreamapi

import (
	"context"
	"errors"
	"net/http"

	"modelharbor/internal/domain"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/upstreamsync"
)

// syncError 是同步入口（单账号 / 批次 / 连接初始化）的统一错误码映射。
//
//   - 会话不可续期 → 409 reauth_required（e2e 与前端 SESSION_ERROR_CODES 口径）；
//   - 同步程序错误/上游 5xx/畸形响应 → 502 management_sync_failed（保留旧快照）；
//   - 仅当错误明确属于"会话可用性"或"身份变化"时才给出更具体的码。
func (h *handler) syncError(w http.ResponseWriter, err error) {
	var validation *domain.ValidationError
	switch {
	case errors.As(err, &validation):
		h.fail(w, http.StatusBadRequest, validation.Code, validation.Message)
	case errors.Is(err, persistence.ErrNotFound):
		h.fail(w, http.StatusNotFound, domain.CodeAccountNotFound, "账号不存在")
	case errors.Is(err, upstreamsync.ErrSyncBusy):
		h.fail(w, http.StatusConflict, domain.CodeSyncBusy, "此账号正在同步，请稍后刷新")
	case errors.Is(err, managementauth.ErrDisabled):
		h.fail(w, http.StatusConflict, domain.CodeSyncDisabled, "请启用站点和账号并填写管理 Access Token")
	case errors.Is(err, managementauth.ErrUnsupported):
		h.fail(w, http.StatusBadRequest, domain.CodeSyncUnsupported, "当前管理同步仅适配 Sub2API，New API 尚未接入")
	case errors.Is(err, persistence.ErrManagementChanged),
		errors.Is(err, persistence.ErrManagementIdentity),
		errors.Is(err, persistence.ErrSessionAccountDuplicate):
		h.fail(w, http.StatusConflict, domain.CodeSyncIdentityChanged, "同步期间凭证或上游账号身份发生变化，请检查管理凭证后重试")
	case errors.Is(err, managementauth.ErrReauthRequired),
		errors.Is(err, platform.ErrManagementUnauthorized):
		h.fail(w, http.StatusConflict, domain.CodeReauthRequired, "管理会话需要重新认证，请补录或验证并更新凭证后重试")
	case errors.Is(err, managementauth.ErrRefreshBackoff):
		h.fail(w, http.StatusConflict, domain.CodeManagementBackoff, "管理会话续期正在退避，请稍后重试")
	default:
		h.logger().Warn("upstreamapi.management_sync_failed", "errorCode", domain.CodeManagementSyncFailed)
		h.fail(w, http.StatusBadGateway, domain.CodeManagementSyncFailed, "同步未完成，已保留上次有效数据。请检查管理凭证、接口版本和权限")
	}
}

// syncFailureCode 把同步错误归一为批处理结果里的稳定错误码（不返回 HTTP 错误）。
func syncFailureCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, upstreamsync.ErrSyncBusy):
		return domain.CodeSyncBusy
	case errors.Is(err, managementauth.ErrDisabled):
		return domain.CodeSyncDisabled
	case errors.Is(err, managementauth.ErrUnsupported):
		return domain.CodeSyncUnsupported
	case errors.Is(err, persistence.ErrManagementChanged),
		errors.Is(err, persistence.ErrManagementIdentity),
		errors.Is(err, persistence.ErrSessionAccountDuplicate):
		return domain.CodeSyncIdentityChanged
	case errors.Is(err, managementauth.ErrReauthRequired),
		errors.Is(err, platform.ErrManagementUnauthorized):
		return domain.CodeReauthRequired
	case errors.Is(err, managementauth.ErrRefreshBackoff):
		return domain.CodeManagementBackoff
	case errors.Is(err, persistence.ErrNotFound):
		return domain.CodeAccountNotFound
	case errors.Is(err, context.Canceled):
		return "cancelled"
	default:
		return domain.CodeManagementSyncFailed
	}
}

// sessionError 映射会话端点（GET/PUT /session、POST /session/refresh）的错误。
func (h *handler) sessionError(w http.ResponseWriter, err error) {
	var validation *domain.ValidationError
	switch {
	case errors.As(err, &validation):
		h.fail(w, http.StatusBadRequest, validation.Code, validation.Message)
	case errors.Is(err, managementauth.ErrRefreshBackoff):
		h.fail(w, http.StatusConflict, domain.CodeRefreshBackoff, "Refresh Token 续期正在退避，请稍后重试")
	case errors.Is(err, managementauth.ErrReauthRequired):
		h.fail(w, http.StatusConflict, domain.CodeReauthRequired, "未配置可用 Refresh Token 或会话需要重新认证，请补录或验证并更新凭证")
	case errors.Is(err, persistence.ErrManagementIdentity):
		h.fail(w, http.StatusConflict, domain.CodeManagementIdentityMismatch, "当前凭证属于另一个上游用户，不能改绑会话")
	case errors.Is(err, persistence.ErrSessionAccountDuplicate):
		h.fail(w, http.StatusConflict, domain.CodeDuplicateSessionAccount, "同站点已存在绑定此上游用户的账号，不能重复接入")
	case errors.Is(err, persistence.ErrManagementChanged):
		h.fail(w, http.StatusConflict, domain.CodeSyncIdentityChanged, "管理凭证已变化，本次操作未生效，请刷新后重试")
	case errors.Is(err, persistence.ErrNotFound):
		h.fail(w, http.StatusNotFound, domain.CodeAccountNotFound, "账号不存在")
	case errors.Is(err, managementauth.ErrDisabled):
		h.fail(w, http.StatusConflict, domain.CodeSyncDisabled, "请启用站点和账号并填写管理 Access Token")
	case errors.Is(err, managementauth.ErrUnsupported):
		h.fail(w, http.StatusBadRequest, domain.CodeSyncUnsupported, "当前平台不支持管理会话")
	default:
		h.fail(w, http.StatusBadGateway, domain.CodeSessionUpdateFailed, "会话更新或身份验证失败；现有凭证保持不变，请稍后重试")
	}
}

// credentialError 映射凭证轮换（PUT /accounts/{id}/credential 与 PUT/PATCH /accounts/{id}）的错误。
func (h *handler) credentialError(w http.ResponseWriter, err error) {
	var validation *domain.ValidationError
	switch {
	case errors.As(err, &validation):
		h.fail(w, http.StatusBadRequest, validation.Code, validation.Message)
	case errors.Is(err, persistence.ErrNotFound):
		h.fail(w, http.StatusNotFound, domain.CodeAccountNotFound, "账号不存在")
	case errors.Is(err, persistence.ErrManagementIdentity):
		h.fail(w, http.StatusConflict, domain.CodeManagementIdentityMismatch, "新凭证属于另一个上游用户，不能换绑；请使用原账号凭证或先清理该账号下的调用 Key")
	case errors.Is(err, persistence.ErrSessionAccountDuplicate):
		h.fail(w, http.StatusConflict, domain.CodeDuplicateSessionAccount, "同站点已存在绑定此上游用户的账号，不能重复接入")
	case errors.Is(err, persistence.ErrAccountHasKeys):
		h.fail(w, http.StatusConflict, domain.CodeAccountHasKeys, "账号下已有调用 Key，不能直接更换上游身份；请用原身份凭证续期，或先删除该账号下的调用 Key")
	case errors.Is(err, persistence.ErrCredentialSetUnverified):
		h.fail(w, http.StatusConflict, domain.CodeCredentialSetUnverified, "新的 Access Token 无法验证上游身份，不能同时写入 Refresh Token；请确认 Access Token 有效后重试，或先只更新 Access Token")
	case errors.Is(err, persistence.ErrManagementChanged):
		h.fail(w, http.StatusConflict, domain.CodeSyncIdentityChanged, "管理凭证已变化，本次操作未生效，请刷新后重试")
	case errors.Is(err, persistence.ErrDuplicate):
		h.fail(w, http.StatusConflict, domain.CodeDuplicateRecord, "同归属下名称重复")
	default:
		h.logger().Error("upstreamapi.credential_rotation_failed", "errorCode", domain.CodeStorageError)
		h.fail(w, http.StatusInternalServerError, domain.CodeStorageError, "凭证更新失败")
	}
}

// tokenWriteError 映射上游 Key 写回（改名/配额/到期/启停/删除/按分组创建）的错误。
func (h *handler) tokenWriteError(w http.ResponseWriter, err error) {
	var validation *domain.ValidationError
	switch {
	case errors.As(err, &validation):
		h.fail(w, http.StatusBadRequest, validation.Code, validation.Message)
	case errors.Is(err, persistence.ErrNotFound):
		h.fail(w, http.StatusNotFound, domain.CodeTokenNotFound, "账号 Key 不存在")
	case errors.Is(err, persistence.ErrTokenRouted):
		h.fail(w, http.StatusConflict, codeTokenInUse, "该 Key 仍被路由引用，请先移除相关路由候选")
	case errors.Is(err, managementauth.ErrReauthRequired),
		errors.Is(err, managementauth.ErrDisabled),
		errors.Is(err, platform.ErrManagementUnauthorized):
		h.fail(w, http.StatusConflict, domain.CodeManagementSessionRequired, "上游会话不可用，请先在账号中续期或更新管理凭证")
	case errors.Is(err, platform.ErrManagementForbidden):
		h.fail(w, http.StatusConflict, domain.CodeUpstreamForbidden, "上游拒绝此操作（权限不足），请检查该管理凭证的上游权限")
	case errors.Is(err, managementauth.ErrRefreshBackoff):
		h.fail(w, http.StatusConflict, domain.CodeManagementBackoff, "上游会话续期正在退避，请稍后重试")
	case errors.Is(err, managementauth.ErrUnsupported):
		h.fail(w, http.StatusBadRequest, domain.CodeUnsupportedPlatform, "当前平台不支持上游写操作")
	case errors.Is(err, platform.ErrKeyGone):
		h.fail(w, http.StatusNotFound, domain.CodeUpstreamKeyGone, "该 Key 在上游已不存在，请删除本地记录或重新导入")
	case errors.Is(err, persistence.ErrManagementChanged):
		h.fail(w, http.StatusConflict, domain.CodeSyncIdentityChanged, "管理凭证已变化，本次操作未生效，请刷新后重试")
	case errors.Is(err, persistence.ErrSessionAccountDuplicate):
		h.fail(w, http.StatusConflict, domain.CodeDuplicateSessionAccount, "同站点已存在绑定此上游用户的账号，不能重复接入")
	default:
		h.logger().Warn("upstreamapi.token_write_failed", "errorCode", domain.CodeUpstreamWriteFailed)
		h.fail(w, http.StatusBadGateway, domain.CodeUpstreamWriteFailed, "上游操作未完成，本地未变更；请检查凭证与上游权限")
	}
}

// billingInspectionError 映射 POST /tokens/{id}/inspect-billing 的错误（docs/plan-m4.md §7）。
func (h *handler) billingInspectionError(w http.ResponseWriter, err error) {
	var validation *domain.ValidationError
	switch {
	case errors.As(err, &validation):
		h.fail(w, http.StatusBadRequest, validation.Code, validation.Message)
	case errors.Is(err, persistence.ErrBillingManual):
		h.fail(w, http.StatusConflict, domain.CodeBillingManualLocked, "计费已人工锁定，请先解除锁定后再核验")
	case errors.Is(err, persistence.ErrBillingInspectionStale):
		h.fail(w, http.StatusConflict, domain.CodeBillingInspectionStale, "账号凭证或代次在核验期间发生变化，结果未写回；请重新核验")
	case errors.Is(err, upstreamsync.ErrBillingUnsupported),
		errors.Is(err, managementauth.ErrUnsupported):
		h.fail(w, http.StatusBadRequest, domain.CodeUnsupportedBillingInspection, "仅 Sub2API 支持自动计费核验")
	case errors.Is(err, persistence.ErrNotFound), errors.Is(err, persistence.ErrBillingTokenGone):
		h.fail(w, http.StatusNotFound, domain.CodeTokenNotFound, "账号 Key 不存在")
	case errors.Is(err, managementauth.ErrReauthRequired),
		errors.Is(err, managementauth.ErrDisabled),
		errors.Is(err, platform.ErrManagementUnauthorized):
		h.fail(w, http.StatusConflict, domain.CodeManagementSessionRequired, "上游会话不可用，请先在账号中续期或更新管理凭证")
	case errors.Is(err, managementauth.ErrRefreshBackoff):
		h.fail(w, http.StatusConflict, domain.CodeManagementBackoff, "上游会话续期正在退避，请稍后重试")
	default:
		h.logger().Warn("upstreamapi.billing_inspection_failed", "errorCode", domain.CodeBillingInspectionFailed)
		h.fail(w, http.StatusBadGateway, domain.CodeBillingInspectionFailed, "计费核验失败，请稍后重试或手动确认")
	}
}
