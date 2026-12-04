// Package config 负责加载 YAML 配置并解析 key 白名单。
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

type Limits struct {
	TextMaxBytes   int   `yaml:"text_max_bytes"`
	FileMaxBytes   int64 `yaml:"file_max_bytes"`
	MaxItems       int   `yaml:"max_items"`
	MaxSpaceBytes  int64 `yaml:"max_space_bytes"`
	MaxImagePixels int64 `yaml:"max_image_pixels"`
	// GlobalMaxBytes 为全部空间合计的兜底上限，0 表示不启用。
	GlobalMaxBytes int64 `yaml:"global_max_bytes"`
}

type RateLimit struct {
	AuthFailMax     int `yaml:"auth_fail_max"`
	AuthFailWindowS int `yaml:"auth_fail_window_seconds"`
	CooldownS       int `yaml:"cooldown_seconds"`
	RequestsPerMin  int `yaml:"requests_per_minute"`
	UploadsPerMin   int `yaml:"uploads_per_minute"`
}

type Config struct {
	Listen    string    `yaml:"listen"`
	DataDir   string    `yaml:"data_dir"`
	Keys      []string  `yaml:"keys"`
	Limits    Limits    `yaml:"limits"`
	RateLimit RateLimit `yaml:"rate_limit"`
	// TrustedProxies 为额外受信反代的 IP/CIDR（回环地址始终受信）。
	// 仅来自这些地址的请求才会采信 X-Real-IP；容器部署时填 Docker 网络网段。
	TrustedProxies []string `yaml:"trusted_proxies"`

	// KeyHashes 为解析后的白名单 SHA-256 摘要。
	KeyHashes [][32]byte `yaml:"-"`
	// PlaintextKeys 为配置中以明文填写的 key 数量（用于启动时告警）。
	PlaintextKeys int `yaml:"-"`
	// TrustedNets 为 TrustedProxies 解析后的网段。
	TrustedNets []*net.IPNet `yaml:"-"`
	// Warnings 为 Finalize 时下调超限配置的说明，启动日志会打印。
	Warnings []string `yaml:"-"`
}

// 硬上限。配置写得更大也会被压到这里，避免 8GB 家庭机被一次请求或一份笔误配置打满。
// max_image_pixels 与 media.hardMaxPixels 保持同一数值。
const (
	hardTextMaxBytes   = 256 << 10 // 256 KiB
	hardFileMaxBytes   = 32 << 20  // 32 MiB
	hardMaxItems       = 2000
	hardMaxSpaceBytes  = 2 << 30 // 2 GiB
	hardMaxImagePixels = 24_000_000
)

func Default() Config {
	return Config{
		Listen:  "127.0.0.1:8080",
		DataDir: "./data",
		Limits: Limits{
			TextMaxBytes:   10 * 1024,
			FileMaxBytes:   5 * 1024 * 1024,
			MaxItems:       100,
			MaxSpaceBytes:  200 * 1024 * 1024,
			MaxImagePixels: 20_000_000,
		},
		RateLimit: RateLimit{
			AuthFailMax:     5,
			AuthFailWindowS: 60,
			CooldownS:       300,
			RequestsPerMin:  240,
			UploadsPerMin:   20,
		},
	}
}

func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置文件: %w", err)
	}
	cfg := Default()
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件: %w", err)
	}
	if err := cfg.Finalize(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Finalize 校验配置并解析白名单。白名单为空时拒绝启动。
// 超过硬上限的限额会被下调，并记入 Warnings，不拒绝启动。
func (c *Config) Finalize() error {
	c.Warnings = nil
	if c.Listen == "" {
		return errors.New("listen 不能为空")
	}
	if c.DataDir == "" {
		return errors.New("data_dir 不能为空")
	}
	if c.Limits.TextMaxBytes <= 0 || c.Limits.FileMaxBytes <= 0 || c.Limits.MaxItems <= 0 || c.Limits.MaxSpaceBytes <= 0 {
		return errors.New("limits 中的上限必须为正数")
	}
	hashes, plain, err := ParseKeys(c.Keys)
	if err != nil {
		return err
	}
	if len(hashes) == 0 {
		return errors.New("白名单 keys 为空，拒绝启动（请先配置至少一个 key）")
	}
	nets, err := ParseTrustedProxies(c.TrustedProxies)
	if err != nil {
		return err
	}
	c.TrustedNets = nets
	c.KeyHashes = hashes
	c.PlaintextKeys = plain
	c.clampLimits()
	return nil
}

func (c *Config) clampLimits() {
	clamp := func(name string, cur, max int64, set func(int64)) {
		if cur > max {
			c.Warnings = append(c.Warnings, fmt.Sprintf("%s %d 超过硬上限 %d，已下调", name, cur, max))
			set(max)
		}
	}
	clamp("text_max_bytes", int64(c.Limits.TextMaxBytes), hardTextMaxBytes, func(n int64) { c.Limits.TextMaxBytes = int(n) })
	clamp("file_max_bytes", c.Limits.FileMaxBytes, hardFileMaxBytes, func(n int64) { c.Limits.FileMaxBytes = n })
	clamp("max_items", int64(c.Limits.MaxItems), hardMaxItems, func(n int64) { c.Limits.MaxItems = int(n) })
	clamp("max_space_bytes", c.Limits.MaxSpaceBytes, hardMaxSpaceBytes, func(n int64) { c.Limits.MaxSpaceBytes = n })
	clamp("max_image_pixels", c.Limits.MaxImagePixels, hardMaxImagePixels, func(n int64) { c.Limits.MaxImagePixels = n })
}

// ParseKeys 解析白名单条目：`sha256:<64 位十六进制>` 或明文（启动时即哈希）。
func ParseKeys(entries []string) ([][32]byte, int, error) {
	seen := map[[32]byte]bool{}
	var out [][32]byte
	plain := 0
	for i, e := range entries {
		if e == "" {
			return nil, 0, fmt.Errorf("keys[%d] 为空字符串", i)
		}
		var h [32]byte
		if strings.HasPrefix(e, "sha256:") {
			b, err := hex.DecodeString(strings.ToLower(strings.TrimPrefix(e, "sha256:")))
			if err != nil || len(b) != 32 {
				return nil, 0, fmt.Errorf("keys[%d] 的 sha256 摘要格式不正确（需要 64 位十六进制）", i)
			}
			copy(h[:], b)
		} else {
			h = sha256.Sum256([]byte(e))
			plain++
		}
		if !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out, plain, nil
}

// ParseTrustedProxies 解析受信反代列表，每项为 CIDR 或单个 IP。
func ParseTrustedProxies(entries []string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for i, e := range entries {
		e = strings.TrimSpace(e)
		if !strings.Contains(e, "/") {
			ip := net.ParseIP(e)
			if ip == nil {
				return nil, fmt.Errorf("trusted_proxies[%d] 不是合法的 IP 或 CIDR: %q", i, e)
			}
			bits := 32
			if ip.To4() == nil {
				bits = 128
			}
			e = fmt.Sprintf("%s/%d", e, bits)
		}
		_, n, err := net.ParseCIDR(e)
		if err != nil {
			return nil, fmt.Errorf("trusted_proxies[%d] 不是合法的 IP 或 CIDR: %q", i, e)
		}
		out = append(out, n)
	}
	return out, nil
}
