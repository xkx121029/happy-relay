// Package httpx 封装各渠道共用的 HTTP 调用。
// 普通请求带超时；SSE 请求关闭压缩与超时，避免流式透传被缓冲/截断。
package httpx

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"time"
)

var (
	// Normal 用于非流式请求（模型列表、换票、签到等）。
	Normal = &http.Client{Timeout: 180 * time.Second}
	// Stream 用于 SSE 聊天请求。
	Stream = &http.Client{
		Timeout: 0,
		Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DisableCompression:  true,
			MaxIdleConns:        64,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     90 * time.Second,
			ForceAttemptHTTP2:   true,
		},
	}
)

// Do 发起请求并读完响应体（调用方不需要再关 Body）。
func Do(ctx context.Context, method, url string, headers map[string]string, body []byte) (*http.Response, []byte, error) {
	resp, err := do(ctx, Normal, method, url, headers, body)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp, nil, err
	}
	return resp, data, nil
}

// DoStream 发起流式请求，返回未读取的响应体，调用方负责关闭。
func DoStream(ctx context.Context, method, url string, headers map[string]string, body []byte) (*http.Response, error) {
	return do(ctx, Stream, method, url, headers, body)
}

func do(ctx context.Context, c *http.Client, method, url string, headers map[string]string, body []byte) (*http.Response, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return c.Do(req)
}
