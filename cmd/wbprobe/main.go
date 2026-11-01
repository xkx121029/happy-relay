// wbprobe 是一次性诊断工具：用给定凭证跑一遍真实的 WorkBuddy Chat() 链路，
// 打印上游到底回了什么。只读，不写库（st 传 nil）。
//
//	go run ./cmd/wbprobe -realm global -uid u -token tok -model deepseek-v4.1-flash -prompt 你好
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

func main() {
	realm := flag.String("realm", "global", "global | cn")
	uid := flag.String("uid", "", "账号 uid")
	token := flag.String("token", "", "access_token")
	model := flag.String("model", "deepseek-v4.1-flash", "上游模型名")
	prompt := flag.String("prompt", "你好", "用户消息")
	system := flag.Bool("system", false, "首条先塞 system（模拟带系统提示的客户端）")
	flag.Parse()

	if *token == "" {
		fmt.Println("缺 -token")
		os.Exit(1)
	}

	msgs := []relay.ChatMessage{}
	if *system {
		msgs = append(msgs, relay.ChatMessage{Role: "system", Content: "You are a helpful assistant."})
	}
	msgs = append(msgs, relay.ChatMessage{Role: "user", Content: *prompt})

	up := relay.Upstream{
		BaseURL: relay.WBBase(*realm),
		// WorkBuddyAdapter 零值即可：st 为 nil 时 WBEnsureToken 只在内存里操作。
		Provider: store.Provider{
			Name: "wbprobe",
			Kind: store.KindWorkBuddy,
			Meta: map[string]string{
				"realm":        *realm,
				"uid":          *uid,
				"access_token": *token,
				// 给一个远期过期时间，避免探针触发令牌刷新（刷新会 rotate refresh token）。
				"expires_at": fmt.Sprintf("%d", time.Now().Add(48*time.Hour).Unix()),
			},
		},
	}

	ad := &relay.WorkBuddyAdapter{}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	start := time.Now()
	out, err := ad.Chat(ctx, up, store.Model{Name: *model, UpstreamName: *model},
		&relay.ChatInput{Messages: msgs}, nil)
	ms := time.Since(start).Milliseconds()

	if err != nil {
		fmt.Printf("FAIL (%dms): %v\n", ms, err)
		if ue, ok := err.(*relay.UpstreamError); ok {
			fmt.Printf("  status=%d body=%s\n", ue.StatusCode, ue.Body)
		}
		os.Exit(2)
	}
	fmt.Printf("OK (%dms) model=%s\n", ms, out.Model)
	fmt.Printf("  content: %.200s\n", out.Content)
	fmt.Printf("  usage: prompt=%d completion=%d total=%d\n",
		out.Usage.PromptTokens, out.Usage.CompletionTokens, out.Usage.TotalTokens)
}
