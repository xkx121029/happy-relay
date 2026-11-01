// Package config 负责从环境变量装载服务运行配置。
// 自用场景下所有配置均可用环境变量覆盖，便于 Docker 部署。
package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Config struct {
	Addr           string // HTTP 监听地址，默认 :8787
	DataDir        string // 数据目录
	DBPath         string // SQLite 文件路径
	PublicURL      string // 对外可访问地址，用于拼接生成结果链接
	MaxLogRows     int    // 请求日志保留条数上限
	TimeoutSec     int    // 单次上游请求兜底超时（秒）
	VideoPollSec   int    // 视频任务后台轮询间隔（秒）
	DisableLogBody bool   // 是否关闭请求/响应体落库（保护隐私）
	StreamSmooth   bool   // 是否把流式输出平滑成匀速下发
	StreamRate     int    // 平滑输出速率上限（字符/秒）
	HeartbeatSec   int    // SSE 心跳间隔（秒），0 表示关闭
	BreakerFails   int    // 渠道连续失败多少次后熔断（0 关闭）
	BreakerCoolSec int    // 熔断冷却时间（秒）
	AlertWebhook   string // 渠道熔断/失败时推送告警的 Webhook 地址（飞书/企业微信机器人）

	TLSCert string // TLS 证书路径（配置后启用 HTTPS，自动升级 HTTP/2）
	TLSKey  string // TLS 私钥路径
	H2C     bool   // 明文 HTTP/2（h2c）：无 TLS 时也接受 h2 预检，适合挂在支持 h2c 透传的公网代理后面

	AdminPassword string // 管理员密码（环境变量兜底/换密码通道，设置页配置优先以此为准）

	// AdminAPITokens 是开放管理 API（/open/v1/*）的 Token，逗号分隔多个。
	// 与面板密码相互独立：这是给脚本与 CI 用的程序化入口，忘记面板密码时它仍能救场。
	// 留空时开放 API 整体关闭（fail-closed），绝不会「忘了配置就敞开管理面」。
	AdminAPITokens string

	// TraeProxyAddr 是 TRAE 官网「同源身份代理」的专用监听地址（如 :18790）。
	// 留空则不启动该监听。它以与 trae 完全一致的路径整站反代官网，
	// 供面板 iframe 内嵌使用——trae 前端用 location.origin 拼的绝对 URL
	// 只有大源一致时才不会逃逸（详见 internal/api/traeproxy.go 注释）。
	TraeProxyAddr string
}

func Load() *Config {
	dataDir := getenv("RELAY_DATA_DIR", "./data")
	cfg := &Config{
		Addr:           getenv("RELAY_ADDR", ":8787"),
		DataDir:        dataDir,
		DBPath:         getenv("RELAY_DB", filepath.Join(dataDir, "relay.db")),
		PublicURL:      strings.TrimRight(getenv("RELAY_PUBLIC_URL", ""), "/"),
		MaxLogRows:     getenvInt("RELAY_MAX_LOG_ROWS", 20000),
		TimeoutSec:     getenvInt("RELAY_TIMEOUT", 600),
		VideoPollSec:   getenvInt("RELAY_VIDEO_POLL", 10),
		DisableLogBody: getenvBool("RELAY_DISABLE_LOG_BODY", false),
		StreamSmooth: getenvBool("RELAY_STREAM_SMOOTH", true),
		// 1500 字/秒：配合令牌桶 + 单次增量封顶 600ms 的算法，正常流式基本等同裸接上游
		// （只有厂商单次回吐超过 900 字的超大块才会被摊平到 600ms 内下发）；
		// 旧默认 120 字/秒会把整段回复人为拖长数秒，是「比裸接上游慢」的主因。
		StreamRate: getenvInt("RELAY_STREAM_RATE", 1500),
		HeartbeatSec:   getenvIntZero("RELAY_SSE_HEARTBEAT", 15),
		BreakerFails:   getenvIntZero("RELAY_BREAKER_FAILS", 5),
		BreakerCoolSec: getenvInt("RELAY_BREAKER_COOLDOWN", 60),
		AlertWebhook:   getenv("RELAY_ALERT_WEBHOOK", ""),
		TraeProxyAddr:  getenv("TRAE_PROXY_ADDR", ""),

		TLSCert: getenv("RELAY_TLS_CERT", ""),
		TLSKey:  getenv("RELAY_TLS_KEY", ""),
		H2C:     getenvBool("RELAY_H2C", true),

		AdminPassword: getenv("RELAY_ADMIN_PASSWORD", ""),
		AdminAPITokens: getenv("RELAY_ADMIN_API_TOKENS", ""),
	}
	return cfg
}

// Ensure 创建必要目录。
func (c *Config) Ensure() error {
	if err := os.MkdirAll(c.DataDir, 0o755); err != nil {
		return err
	}
	return os.MkdirAll(filepath.Join(c.DataDir, "files"), 0o755)
}

func getenv(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func getenvInt(key string, def int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

// getenvIntZero 与 getenvInt 类似，但允许显式配置为 0（用于关闭某项功能）。
func getenvIntZero(key string, def int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return def
	}
	return n
}

func getenvBool(key string, def bool) bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	switch raw {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}
