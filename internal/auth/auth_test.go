package auth

import (
	"encoding/base64"
	"testing"
	"time"
)

func enc(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

func TestDecodeAndLookup(t *testing.T) {
	keys := []string{"a", "中文 key 🔑", "<script>"}
	var hs [][32]byte
	for _, k := range keys {
		hs = append(hs, HashKey([]byte(k)))
	}
	w := NewWhitelist(hs)
	for _, k := range keys {
		b, err := DecodeHeader(enc(k))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := w.Lookup(b); !ok {
			t.Errorf("key %q 应命中白名单", k)
		}
	}
	b, _ := DecodeHeader(enc("nope"))
	if _, ok := w.Lookup(b); ok {
		t.Error("不在白名单的 key 不应命中")
	}
	s1, _ := w.Lookup([]byte("a"))
	s2, _ := w.Lookup([]byte("<script>"))
	if s1 == s2 || len(s1) != 32 {
		t.Error("不同 key 应得到不同且长度为 32 的 space_id")
	}
	for _, bad := range []string{"", "   ", "!!!"} {
		if _, err := DecodeHeader(bad); err == nil {
			t.Errorf("%q 应解码失败", bad)
		}
	}
}

func TestLimiterCooldown(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter(LimiterConfig{AuthFailMax: 5, AuthFailWindow: time.Minute, Cooldown: 5 * time.Minute, RequestsPerMin: 3, UploadsPerMin: 1})
	l.now = func() time.Time { return now }
	for i := 0; i < 4; i++ {
		if l.Fail("1.2.3.4") {
			t.Fatal("过早冷却")
		}
	}
	if !l.Fail("1.2.3.4") {
		t.Fatal("第 5 次失败应进入冷却")
	}
	if b, _ := l.Blocked("1.2.3.4"); !b {
		t.Fatal("应处于冷却")
	}
	if b, _ := l.Blocked("5.6.7.8"); b {
		t.Fatal("其他 IP 不受影响")
	}
	now = now.Add(5*time.Minute + time.Second)
	if b, _ := l.Blocked("1.2.3.4"); b {
		t.Fatal("冷却应结束")
	}
}

func TestLimiterWindowsAndRates(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter(LimiterConfig{AuthFailMax: 5, AuthFailWindow: time.Minute, Cooldown: time.Minute, RequestsPerMin: 3, UploadsPerMin: 1})
	l.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if !l.AllowRequest("ip") {
			t.Fatal("应允许")
		}
	}
	if l.AllowRequest("ip") {
		t.Fatal("应超限")
	}
	if !l.AllowUpload("ip") || l.AllowUpload("ip") {
		t.Fatal("上传限额异常")
	}
	now = now.Add(61 * time.Second)
	if !l.AllowRequest("ip") {
		t.Fatal("窗口过后应恢复")
	}
	for i := 0; i < 4; i++ {
		l.Fail("x")
	}
	now = now.Add(2 * time.Minute)
	if l.Fail("x") {
		t.Fatal("窗口外的失败不应累计")
	}
	l.Sweep()
}

func TestLimiterCapsClients(t *testing.T) {
	old := maxTrackedClients
	maxTrackedClients = 3
	t.Cleanup(func() { maxTrackedClients = old })
	now := time.Unix(2000, 0)
	l := NewLimiter(LimiterConfig{AuthFailMax: 5, AuthFailWindow: time.Minute, Cooldown: time.Minute, RequestsPerMin: 10, UploadsPerMin: 10})
	l.now = func() time.Time { return now }
	for _, ip := range []string{"1.1.1.1", "2.2.2.2", "3.3.3.3"} {
		if !l.AllowRequest(ip) {
			t.Fatal(ip)
		}
		now = now.Add(time.Second)
	}
	if !l.AllowRequest("4.4.4.4") {
		t.Fatal("达到上限时应淘汰最旧来源而不是拒绝新来源")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.clients) != 3 {
		t.Fatalf("tracked=%d", len(l.clients))
	}
	if _, ok := l.clients[Key("1.1.1.1")]; ok {
		t.Fatal("最久未见的来源应被淘汰")
	}
	if _, ok := l.clients[Key("4.4.4.4")]; !ok {
		t.Fatal("新来源应被跟踪")
	}
}

func TestKeyIPv6(t *testing.T) {
	if Key("2001:db8::1") != Key("2001:db8::2") {
		t.Error("同 /64 应聚合")
	}
	if Key("1.2.3.4") == Key("1.2.3.5") {
		t.Error("IPv4 应区分")
	}
}
