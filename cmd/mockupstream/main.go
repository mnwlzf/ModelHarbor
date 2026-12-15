// Command mockupstream 启动一个本地上游替身，用于手工演示或集成调试。
// 它实现 OpenAI Chat / Anthropic Messages / OpenAI Responses / Gemini 四种协议
// 与 GET /v1/models，不参与生产构建路由。
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"modelharbor/internal/mockupstream"
)

func main() {
	var (
		addr            = flag.String("addr", "127.0.0.1:19090", "监听地址")
		models          = flag.String("models", "deepseek-v4-pro,qwen-max", "逗号分隔的模型名")
		key             = flag.String("key", "sk-upstream", "要求上游 Key 为该值（空=不校验）")
		chatStatus      = flag.Int("chat-status", 0, "chat 固定状态码（0=正常）")
		messagesStatus  = flag.Int("messages-status", 0, "messages 固定状态码（0=正常）")
		responsesStatus = flag.Int("responses-status", 0, "responses 固定状态码（0=正常）")
		geminiStatus    = flag.Int("gemini-status", 0, "gemini 固定状态码（0=正常）")
		// M4：非空时启用 Sub2API 管理面端点（/api/v1/auth/me、/groups/*、/keys*、/auth/refresh）。
		mgmtToken   = flag.String("mgmt-token", "", "管理 Access Token（空=不启用管理面）")
		mgmtRefresh = flag.String("mgmt-refresh", "mock-refresh-token", "管理 Refresh Token")
	)
	flag.Parse()

	list := make([]string, 0, 4)
	for _, raw := range strings.Split(*models, ",") {
		if v := strings.TrimSpace(raw); v != "" {
			list = append(list, v)
		}
	}
	opts := mockupstream.Options{
		Models:          list,
		RequireKey:      *key,
		ChatStatus:      *chatStatus,
		MessagesStatus:  *messagesStatus,
		ResponsesStatus: *responsesStatus,
		GeminiStatus:    *geminiStatus,
	}
	if strings.TrimSpace(*mgmtToken) != "" {
		// 管理面演示：一个默认分组（ID 1，standard，倍率 1.0）与一个调用 Key（密钥 = -key）。
		rate := 1.0
		groupID := int64(1)
		opts.Management = &mockupstream.ManagementConfig{
			AccessToken:  strings.TrimSpace(*mgmtToken),
			RefreshToken: strings.TrimSpace(*mgmtRefresh),
			UserID:       1,
			Username:     "mock-user",
			Groups: []mockupstream.ManagementGroupConfig{{
				ID: groupID, Name: "default", Platform: "openai", Status: "active",
				SubscriptionType: "standard", Rate: &rate,
			}},
			Keys: []mockupstream.ManagementKeyConfig{{
				ID: 11, Name: "mock-key", Secret: *key, Status: "active", GroupID: &groupID,
			}},
		}
	}
	handler := mockupstream.NewHandler(opts)
	srv := &http.Server{Addr: *addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	fmt.Printf("mock upstream listening on http://%s\n", *addr)
	fmt.Printf("models: %s\n", strings.Join(list, ", "))
	fmt.Printf("upstream key: %s\n", *key)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
