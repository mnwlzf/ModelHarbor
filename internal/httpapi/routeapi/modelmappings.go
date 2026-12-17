package routeapi

import (
	"errors"
	"net/http"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// FR-POOL-036/037：模型名称映射管理端点（MH-SPEC-10 §3.3）。

type modelMappingInput struct {
	Alias  string `json:"alias"`
	Target string `json:"target"`
}

func (d Deps) handleListModelMappings(w http.ResponseWriter, r *http.Request) {
	items, err := d.Store.ListModelMappings(r.Context())
	if err != nil {
		d.logger().Error("list model mappings failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取模型名称映射失败")
		return
	}
	if items == nil {
		items = []domain.ModelNameMapping{}
	}
	writeOK(w, map[string]any{"items": items, "total": len(items)})
}

func (d Deps) handleCreateModelMapping(w http.ResponseWriter, r *http.Request) {
	var body modelMappingInput
	if !decodeBody(w, r, &body) {
		return
	}
	item, err := d.Store.CreateModelMapping(r.Context(), body.Alias, body.Target)
	if err != nil {
		d.writeModelMappingError(w, err, "create")
		return
	}
	writeOK(w, item)
}

func (d Deps) handleUpdateModelMapping(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var body modelMappingInput
	if !decodeBody(w, r, &body) {
		return
	}
	item, err := d.Store.UpdateModelMapping(r.Context(), id, body.Alias, body.Target)
	if err != nil {
		d.writeModelMappingError(w, err, "update")
		return
	}
	writeOK(w, item)
}

func (d Deps) handleDeleteModelMapping(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	if err := d.Store.DeleteModelMapping(r.Context(), id); err != nil {
		d.writeModelMappingError(w, err, "delete")
		return
	}
	writeOK(w, map[string]any{"deleted": true, "id": id})
}

func (d Deps) writeModelMappingError(w http.ResponseWriter, err error, action string) {
	var invalid *domain.ValidationError
	switch {
	case errors.As(err, &invalid):
		writeValidationError(w, err)
	case errors.Is(err, persistence.ErrDuplicate):
		writeError(w, http.StatusConflict, domain.CodeDuplicateModelMapping, "模型名称别名已存在")
	case errors.Is(err, persistence.ErrNotFound):
		writeError(w, http.StatusNotFound, domain.CodeModelMappingNotFound, "模型名称映射不存在")
	default:
		d.logger().Error("model mapping "+action+" failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "保存模型名称映射失败")
	}
}
