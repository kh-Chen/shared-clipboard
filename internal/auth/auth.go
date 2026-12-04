// Package auth 实现 key 解码、白名单常量时间校验与来源 IP 限流。
package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

// HeaderName 是承载 base64url(utf8(key)) 的请求头。
const HeaderName = "X-Clipboard-Key"

var ErrInvalidKey = errors.New("invalid key")

// DecodeHeader 解码请求头中的 key；空串、非法编码或空 key 均视为无效。
func DecodeHeader(v string) ([]byte, error) {
	v = strings.TrimRight(strings.TrimSpace(v), "=")
	if v == "" {
		return nil, ErrInvalidKey
	}
	b, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil || len(b) == 0 {
		return nil, ErrInvalidKey
	}
	return b, nil
}

// HashKey 返回 key 字节的 SHA-256。
func HashKey(key []byte) [32]byte { return sha256.Sum256(key) }

// Whitelist 保存白名单摘要。
type Whitelist struct {
	hashes [][32]byte
}

func NewWhitelist(h [][32]byte) *Whitelist { return &Whitelist{hashes: h} }

// Lookup 以常量时间遍历全部白名单项（不因命中提前返回），返回 space_id。
func (w *Whitelist) Lookup(key []byte) (spaceID string, ok bool) {
	h := HashKey(key)
	match := 0
	for i := range w.hashes {
		match |= subtle.ConstantTimeCompare(h[:], w.hashes[i][:])
	}
	if match != 1 {
		return "", false
	}
	return SpaceID(h), true
}

// SpaceID 取 key 摘要十六进制的前 32 位。
func SpaceID(h [32]byte) string { return hex.EncodeToString(h[:])[:32] }
