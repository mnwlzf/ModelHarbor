package httpapi

import (
 "context"
 "net/http"
 "time"
)

func (s *Server) qqBotStatus(w http.ResponseWriter, r *http.Request) {
 write(w, http.StatusOK, map[string]any{"enabled": s.QQBot.Enabled(), "provider": "napcat", "transport": "onebot-v11-http"})
}

func (s *Server) discoverQQBot(w http.ResponseWriter, r *http.Request) {
 if !s.QQBot.Enabled() {
  problem(w, http.StatusConflict, "qqbot_disabled", "尚未配置 NapCat HTTP 地址")
  return
 }
 ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
 defer cancel()
 result, err := s.QQBot.Discover(ctx)
 if err != nil {
  problem(w, http.StatusBadGateway, "qqbot_discovery_failed", "NapCat 发现失败，请检查 HTTP 服务、登录状态、访问令牌及好友/群列表接口权限")
  return
 }
 write(w, http.StatusOK, result)
}
