package api

import (
	"context"
	"log"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// wbrename.go — 导入后自动给账号改一次昵称。
//
// 为什么：批量导入的号昵称是同一套来源（手机号打码 974****3、8 位数字号），
// 摆在一起就是同批产物。改成各自不同的真人风格昵称，配合每日一条真实对话，
// 让每个号看起来是独立注册的。
//
// 时机刻意打散：导入时只排期（rename_next = 现在 + 3~45 分钟随机），
// 由后台循环到点再改。一批 10 个号导入，改名会散在几十分钟里陆续发生，
// 而不是同一秒集中改——这是与「随机等待时间」一致的处理。
//
// 每个号只自动改一次（改名成功即清掉 rename_next）。人工可以在概览页
// 再点「换个名字」，或关掉该号的自动改名。

// wbRenameLoop 每 5 分钟扫一遍到期该改名的渠道。
// 改名是低频动作，5 分钟的精度足够，也让「到点」看起来更像人随手操作。
func (s *Server) wbRenameLoop(ctx context.Context) {
	select {
	case <-time.After(90 * time.Second):
	case <-ctx.Done():
		return
	}
	for {
		s.wbRenameRound(ctx)
		select {
		case <-time.After(5 * time.Minute):
		case <-ctx.Done():
			return
		}
	}
}

// wbRenameRound 处理一轮到期改名。
func (s *Server) wbRenameRound(ctx context.Context) {
	list, err := s.st.ListProviders()
	if err != nil {
		return
	}
	now := time.Now()
	for _, p := range list {
		if p.Kind != store.KindWorkBuddy {
			continue
		}
		if p.Meta[relay.MetaRenameOff] == "1" {
			continue
		}
		raw := strings.TrimSpace(p.Meta[relay.MetaRenameNext])
		if raw == "" {
			continue // 没排期 = 不改（已经改过或没要求改）
		}
		due, perr := time.Parse(time.RFC3339, raw)
		if perr != nil {
			// 排期写坏了：直接清掉，不要每 5 分钟重试一次。
			_ = s.wbPatchMeta(p, func(m map[string]string) { delete(m, relay.MetaRenameNext) })
			continue
		}
		if now.Before(due) {
			continue
		}
		s.wbDoRename(ctx, p, "")
	}
}

// wbDoRename 执行一次改名；want 为空表示自动生成一个不重复的昵称。
// 返回 (新昵称, error)。调用方负责落库以外的展示。
func (s *Server) wbDoRename(ctx context.Context, p store.Provider, want string) (string, error) {
	name := strings.TrimSpace(want)
	if name == "" {
		name = s.wbNewNickname(p.ID)
	}
	if err := s.wbRenameFor(ctx, p, name); err != nil {
		s.wbLogActivity(p, store.WBActRename, false, "", "改名 → "+name, "", 0, wbErrorText(err))
		// 失败不清 rename_next：累加失败计数后推到 2 小时后再试，
		// 免得一次网络抖动就永久放弃改名。
		tries := 1
		if n, e := strconv.Atoi(strings.TrimSpace(p.Meta[relay.MetaRenameTry])); e == nil {
			tries = n + 1
		}
		_ = s.wbPatchMeta(p, func(m map[string]string) {
			m[relay.MetaRenameTry] = strconv.Itoa(tries)
			m[relay.MetaRenameErr] = relay.TruncateText(err.Error(), 160)
			if tries >= 3 {
				delete(m, relay.MetaRenameNext)
				m[relay.MetaRenameOff] = "1"
			} else {
				m[relay.MetaRenameNext] = time.Now().Add(2 * time.Hour).Format(time.RFC3339)
			}
		})
		return "", err
	}

	prev := strings.TrimSpace(p.Meta["nickname"])
	// 上游是「全量回写」语义，改名前后的昵称都记进流水，出事能对得上。
	s.wbLogActivity(p, store.WBActRename, true, "", "昵称 "+prev+" → "+name, "", 0, "")
	_ = s.wbPatchMeta(p, func(m map[string]string) {
		if prev != "" && prev != name {
			m[relay.MetaNicknamePrev] = prev
		}
		m["nickname"] = name
		m[relay.MetaRenamedAt] = time.Now().Format(time.RFC3339)
		m[relay.MetaNicknameIsAuto] = "1"
		delete(m, relay.MetaRenameNext)
		delete(m, relay.MetaRenameTry)
		delete(m, relay.MetaRenameErr)
	})
	log.Printf("[rename] 渠道「%s」昵称已改为「%s」（原名「%s」）", p.Name, name, prev)
	return name, nil
}

// wbRenameFor 是可注入点：单测替换掉真实上游调用。
// 签名收 store.Provider 而不是 relay 的账号结构——后者未导出，跨包无法命名。
func (s *Server) wbRenameFor(ctx context.Context, p store.Provider, name string) error {
	if s.wbRename != nil {
		return s.wbRename(ctx, p, name)
	}
	acc, err := relay.WBEnsureToken(ctx, s.st, p, false)
	if err != nil {
		return err
	}
	err = relay.WBSetNickname(ctx, acc, name)
	// 上游 401：令牌被服务端作废/轮换（JWT exp 仍有效）→ 强制刷新一次重试。
	if err != nil && relay.WBIsUnauthorized(err) && acc.RefreshToken != "" {
		if fresh, ferr := relay.WBEnsureToken(ctx, s.st, p, true); ferr == nil && fresh.AccessToken != acc.AccessToken {
			acc = fresh
			err = relay.WBSetNickname(ctx, acc, name)
		} else if ferr != nil {
			err = ferr
		}
	}
	return err
}

// wbNewNickname 生成一个与现有账号都不重名的昵称。
func (s *Server) wbNewNickname(selfID int64) string {
	taken := map[string]bool{}
	if list, err := s.st.ListProviders(); err == nil {
		for _, p := range list {
			if p.ID == selfID {
				continue
			}
			if n := strings.TrimSpace(p.Meta["nickname"]); n != "" {
				taken[n] = true
			}
		}
	}
	return relay.WBPickNickname(taken, 20)
}

// wbScheduleRename 给渠道排一次改名（offset 为延迟多久）。
func (s *Server) wbScheduleRename(p store.Provider, offset time.Duration) error {
	return s.wbPatchMeta(p, func(m map[string]string) {
		delete(m, relay.MetaRenameOff)
		delete(m, relay.MetaRenameTry)
		delete(m, relay.MetaRenameErr)
		m[relay.MetaRenameNext] = time.Now().Add(offset).Format(time.RFC3339)
	})
}

// wbNextRenameAt 返回首次改名的延迟：3~45 分钟随机。
// 批量导入时调用方还会叠加按序号递增的间隔，让整批散得更开。
func wbNextRenameAt() time.Duration {
	return time.Duration(3+rand.Intn(43)) * time.Minute
}

// ---------- HTTP ----------

// handleWBRename 手动改名。
//
//	POST /api/providers/{id}/wb-rename  {"action":"now"}          立刻换成随机昵称
//	POST /api/providers/{id}/wb-rename  {"action":"now","name":"林予安"}
//	POST /api/providers/{id}/wb-rename  {"action":"off"}          关闭自动改名
//	POST /api/providers/{id}/wb-rename  {"action":"on"}           重新排一次自动改名
func (s *Server) handleWBRename(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindWorkBuddy {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "仅 workbuddy 渠道支持改名")
		return
	}
	var req struct {
		Action string `json:"action"`
		Name   string `json:"name"`
	}
	_ = decodeBody(r, &req)

	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "now":
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		name, rerr := s.wbDoRename(ctx, p, req.Name)
		if rerr != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": false, "status": "failed", "reason": rerr.Error(),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "status": "renamed", "nickname": name, "prev": p.Meta["nickname"],
		})

	case "off":
		if err := s.wbPatchMeta(p, func(m map[string]string) {
			delete(m, relay.MetaRenameNext)
			m[relay.MetaRenameOff] = "1"
		}); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "off"})

	case "on":
		want := wbNextRenameAt()
		if err := s.wbScheduleRename(p, want); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":      "scheduled",
			"rename_next": time.Now().Add(want).Format(time.RFC3339),
		})

	default:
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "action 只支持 now / on / off")
	}
}
