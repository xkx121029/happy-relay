package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"time"
)

// ForwardProxy 是一条「中继自托管前向代理」的配置：把上游地址内嵌在 /p/ 路由后，
// 渠道的 base_url 填成 https://<relay>/p/<slug>（配合 X-Proxy-Key 头携带访问密钥）
// 即可让中继替它去打目标，适合中继所在网络比客户端更通的场景。
//
// 每条代理有独立 access_key（防滥用）与可选 api_key（转发时注入为 Bearer，
// 等价于把上游密钥收口在代理条目里，渠道本身不必再存上游密钥）。
//
// 安全约定：api_key / access_key 是 json:"-"，绝不下发明文；只回显打码值。
type ForwardProxy struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Slug       string `json:"slug"`
	TargetBase string `json:"target_base"` // 上游基址，如 https://api.openai.com（不含版本段）
	APIKey     string `json:"-"`           // 转发时注入的 Bearer 密钥，json:"-" 不序列化
	AccessKey  string `json:"-"`           // 访问 /p/ 端点所需的独立密钥，json:"-" 不序列化
	Enabled    bool   `json:"enabled"`
	Remark     string `json:"remark"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`

	// 派生展示字段（不入表）。
	APIKeyMask     string `json:"api_key_mask,omitempty"`
	AccessKeyMask  string `json:"access_key_mask,omitempty"`
}

func maskSecret(s string) string {
	if s == "" {
		return ""
	}
	if len(s) <= 8 {
		return "****"
	}
	return s[:6] + "****"
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		// 密码学随机失败极罕见，退化为时间盐，不影响功能正确性。
		return hex.EncodeToString([]byte(time.Now().Format("150405.000000000")))
	}
	return hex.EncodeToString(b)
}

func scanProxy(rows *sql.Rows) (ForwardProxy, error) {
	var p ForwardProxy
	var en int
	var ak, ask sql.NullString
	if err := rows.Scan(&p.ID, &p.Name, &p.Slug, &p.TargetBase, &ak, &ask, &en, &p.Remark, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return p, err
	}
	p.Enabled = en == 1
	p.APIKey = ak.String
	p.AccessKey = ask.String
	p.APIKeyMask = maskSecret(p.APIKey)
	p.AccessKeyMask = maskSecret(p.AccessKey)
	return p, nil
}

// ListRelayProxies 返回全部前向代理条目（密钥打码，不看明文）。
func (s *Store) ListRelayProxies() ([]ForwardProxy, error) {
	rows, err := s.db.Query(`SELECT id,name,slug,target_base,api_key,access_key,enabled,remark,created_at,updated_at FROM proxies ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ForwardProxy{}
	for rows.Next() {
		p, err := scanProxy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetRelayProxy 按 id 取单条（含明文密钥，仅服务端内部使用）。
func (s *Store) GetRelayProxy(id int64) (ForwardProxy, error) {
	var p ForwardProxy
	var en int
	var ak, ask sql.NullString
	err := s.db.QueryRow(`SELECT id,name,slug,target_base,api_key,access_key,enabled,remark,created_at,updated_at FROM proxies WHERE id=?`, id).
		Scan(&p.ID, &p.Name, &p.Slug, &p.TargetBase, &ak, &ask, &en, &p.Remark, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.Enabled = en == 1
	p.APIKey = ak.String
	p.AccessKey = ask.String
	p.APIKeyMask = maskSecret(p.APIKey)
	p.AccessKeyMask = maskSecret(p.AccessKey)
	return p, nil
}

// GetProxyBySlug 按 slug 取单条（含明文密钥，仅服务端内部使用）。
func (s *Store) GetProxyBySlug(slug string) (ForwardProxy, error) {
	var p ForwardProxy
	var en int
	var ak, ask sql.NullString
	err := s.db.QueryRow(`SELECT id,name,slug,target_base,api_key,access_key,enabled,remark,created_at,updated_at FROM proxies WHERE slug=?`, slug).
		Scan(&p.ID, &p.Name, &p.Slug, &p.TargetBase, &ak, &ask, &en, &p.Remark, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.Enabled = en == 1
	p.APIKey = ak.String
	p.AccessKey = ask.String
	p.APIKeyMask = maskSecret(p.APIKey)
	p.AccessKeyMask = maskSecret(p.AccessKey)
	return p, nil
}

// SaveProxy 新建或更新一条代理。id==0 视为新建；新建时若未给 access_key 会自动生成。
// api_key / access_key 由调用方（API 层）解析好最终值后传入：空串即清空，非空即写入。
func (s *Store) SaveProxy(p ForwardProxy) (ForwardProxy, error) {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return p, errors.New("代理名称不能为空")
	}
	p.TargetBase = strings.TrimSpace(p.TargetBase)
	if p.TargetBase == "" {
		return p, errors.New("目标地址不能为空")
	}
	if !strings.HasPrefix(p.TargetBase, "http://") && !strings.HasPrefix(p.TargetBase, "https://") {
		return p, errors.New("目标地址必须以 http:// 或 https:// 开头")
	}
	if u, err := url.Parse(p.TargetBase); err != nil || u.Host == "" {
		return p, errors.New("目标地址无法解析，请检查格式")
	}
	p.Slug = strings.TrimSpace(p.Slug)
	if p.Slug == "" {
		p.Slug = "px-" + randHex(8)
	}
	p.Remark = strings.TrimSpace(p.Remark)
	ts := now()
	if p.ID == 0 {
		if p.AccessKey == "" {
			p.AccessKey = randHex(32)
		}
		res, err := s.db.Exec(`INSERT INTO proxies
			(name,slug,target_base,api_key,access_key,enabled,remark,created_at,updated_at)
			VALUES (?,?,?,?,?,?,?,?,?)`,
			p.Name, p.Slug, p.TargetBase, p.APIKey, p.AccessKey, boolInt(p.Enabled), p.Remark, ts, ts)
		if err != nil {
			return p, err
		}
		p.ID, _ = res.LastInsertId()
		p.CreatedAt, p.UpdatedAt = ts, ts
		s.bumpGen()
		return p, nil
	}
	_, err := s.db.Exec(`UPDATE proxies SET name=?,slug=?,target_base=?,api_key=?,access_key=?,enabled=?,remark=?,updated_at=? WHERE id=?`,
		p.Name, p.Slug, p.TargetBase, p.APIKey, p.AccessKey, boolInt(p.Enabled), p.Remark, ts, p.ID)
	if err != nil {
		return p, err
	}
	p.UpdatedAt = ts
	s.bumpGen()
	return p, nil
}

// DeleteRelayProxy 删除一条前向代理。
func (s *Store) DeleteRelayProxy(id int64) error {
	if _, err := s.db.Exec(`DELETE FROM proxies WHERE id=?`, id); err != nil {
		return err
	}
	s.bumpGen()
	return nil
}

// FindProxyForHost 在已启用代理里找「目标主机匹配且 access_key 一致」的条目，
// 供 /p/https://host/... 原样转发形态做 SSRF 白名单 + 鉴权。
// 找不到返回 (ForwardProxy{}, false)。
func (s *Store) FindProxyForHost(host, accessKey string) (ForwardProxy, bool) {
	list, err := s.ListRelayProxies()
	if err != nil {
		return ForwardProxy{}, false
	}
	want := strings.ToLower(strings.TrimSuffix(host, "."))
	for _, p := range list {
		if !p.Enabled || p.AccessKey != accessKey {
			continue
		}
		u, err := url.Parse(p.TargetBase)
		if err != nil || u.Host == "" {
			continue
		}
		h := strings.ToLower(strings.TrimSuffix(u.Host, "."))
		if h == want {
			return p, true
		}
	}
	return ForwardProxy{}, false
}
