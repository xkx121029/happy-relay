package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// wbcred_batch_test.go — 批量导入的入参校验与逐条结果回报。
//
// 真正打上游的那部分（拉模型目录）没法在单测里跑，所以这里只覆盖
// 「不碰网络就能判定的」行为：条数上限、空内容、失败不影响后续。

func callWBCredBatch(t *testing.T, s *Server, body string) (int, wbCredBatchResult) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/providers/wb-credential/batch",
		strings.NewReader(body))
	w := httptest.NewRecorder()
	s.handleWBCredentialImportBatch(w, req)
	var out wbCredBatchResult
	if w.Body.Len() > 0 {
		_ = json.Unmarshal(w.Body.Bytes(), &out)
	}
	return w.Code, out
}

// TestWBCredBatchRejectsEmpty：一条都没有直接拒，不进循环。
func TestWBCredBatchRejectsEmpty(t *testing.T) {
	s := newTestServer(t)
	code, _ := callWBCredBatch(t, s, `{"items":[]}`)
	if code != http.StatusBadRequest {
		t.Fatalf("空批次应返回 400，实际 %d", code)
	}
}

// TestWBCredBatchRejectsTooMany：超过上限要明确告知收到了多少条，
// 而不是静默截断——用户会以为全导进来了。
func TestWBCredBatchRejectsTooMany(t *testing.T) {
	s := newTestServer(t)
	items := make([]string, wbCredBatchMax+1)
	for i := range items {
		items[i] = `{"text":"{}"}`
	}
	code, _ := callWBCredBatch(t, s, `{"items":[`+strings.Join(items, ",")+`]}`)
	if code != http.StatusBadRequest {
		t.Fatalf("超限应返回 400，实际 %d", code)
	}
}

// TestWBCredBatchEmptyTextMarkedFailed：空内容的条目单独失败，
// 不影响同批其它条目，且回报里能看出是哪一条（靠 file 字段）。
func TestWBCredBatchEmptyTextMarkedFailed(t *testing.T) {
	s := newTestServer(t)
	code, out := callWBCredBatch(t, s, `{"items":[
		{"file":"a.json","text":""},
		{"file":"b.json","text":"   "}
	]}`)
	if code != http.StatusOK {
		t.Fatalf("部分失败仍应返回 200，实际 %d", code)
	}
	if out.Total != 2 || out.Failed != 2 || out.Created != 0 {
		t.Fatalf("汇总不符：%+v", out)
	}
	if len(out.Items) != 2 {
		t.Fatalf("应回报 2 条，实际 %d", len(out.Items))
	}
	for i, want := range []string{"a.json", "b.json"} {
		if out.Items[i].File != want {
			t.Errorf("第 %d 条文件名应回显 %q，实际 %q", i, want, out.Items[i].File)
		}
		if out.Items[i].OK {
			t.Errorf("第 %d 条不该标成功", i)
		}
		if out.Items[i].Error == "" {
			t.Errorf("第 %d 条应有失败原因", i)
		}
	}
}

// TestWBCredBatchInvalidJSON：请求体不是合法 JSON 时给 400。
func TestWBCredBatchInvalidJSON(t *testing.T) {
	s := newTestServer(t)
	code, _ := callWBCredBatch(t, s, `{oops}`)
	if code != http.StatusBadRequest {
		t.Fatalf("非法 JSON 应返回 400，实际 %d", code)
	}
}

// TestWBCredBatchBadCredentialNoChannel：内容是合法 JSON 但不是凭据文件时，
// 报错要能读懂，并且不留下任何渠道记录。
func TestWBCredBatchBadCredentialNoChannel(t *testing.T) {
	s := newTestServer(t)
	// store 首次打开会播种一批内置渠道，只比 workbuddy 的数量。
	wbCount := func() int {
		list, err := s.st.ListProviders()
		if err != nil {
			t.Fatalf("读渠道失败：%v", err)
		}
		n := 0
		for _, p := range list {
			if p.Kind == "workbuddy" {
				n++
			}
		}
		return n
	}
	before := wbCount()

	code, out := callWBCredBatch(t, s, `{"items":[{"file":"x.json","text":"{\"foo\":1}"}]}`)
	if code != http.StatusOK {
		t.Fatalf("应返回 200 并逐条回报失败，实际 %d", code)
	}
	if out.Failed != 1 {
		t.Fatalf("应失败 1 条，实际 %+v", out)
	}
	if !strings.Contains(out.Items[0].Error, "accessToken") {
		t.Errorf("错误应指出缺少 accessToken，实际 %q", out.Items[0].Error)
	}
	if after := wbCount(); after != before {
		t.Fatalf("解析失败不该建渠道，workbuddy 渠道数 %d → %d", before, after)
	}
}
