package auth

import (
	"net"
	"sync"
	"time"
)

type LimiterConfig struct {
	AuthFailMax    int
	AuthFailWindow time.Duration
	Cooldown       time.Duration
	RequestsPerMin int
	UploadsPerMin  int
}

type client struct {
	fails        []time.Time
	reqs         []time.Time
	uploads      []time.Time
	blockedUntil time.Time
	seen         time.Time
}

// maxTrackedClients 限制限流表的条目数。超过时淘汰最久未见的来源（仍在冷却的尽量保留）。
// 测试可临时调低。
var maxTrackedClients = 4096

// Limiter 按来源 IP 做鉴权失败冷却、总请求速率与上传频率限制。
type Limiter struct {
	mu      sync.Mutex
	cfg     LimiterConfig
	clients map[string]*client
	now     func() time.Time
}

func NewLimiter(cfg LimiterConfig) *Limiter {
	return &Limiter{cfg: cfg, clients: map[string]*client{}, now: time.Now}
}

// Key 将 IP 归一化为限流键：IPv6 按 /64 聚合，避免通过换地址绕过。
func Key(ip string) string {
	p := net.ParseIP(ip)
	if p == nil {
		return ip
	}
	if v4 := p.To4(); v4 != nil {
		return v4.String()
	}
	return p.Mask(net.CIDRMask(64, 128)).String()
}

func (l *Limiter) get(k string) *client {
	now := l.now()
	if c := l.clients[k]; c != nil {
		c.seen = now
		return c
	}
	limit := maxTrackedClients
	if limit < 1 {
		limit = 1
	}
	if len(l.clients) >= limit {
		l.evictOldestLocked(now)
	}
	c := &client{seen: now}
	l.clients[k] = c
	return c
}

// evictOldestLocked 删掉一条跟踪记录。优先删不在冷却期的、最久没有请求的来源。
func (l *Limiter) evictOldestLocked(now time.Time) {
	oldestK, found := l.oldestKey(now, true)
	if !found {
		oldestK, found = l.oldestKey(now, false)
	}
	if found {
		delete(l.clients, oldestK)
	}
}

func (l *Limiter) oldestKey(now time.Time, skipBlocked bool) (string, bool) {
	var oldestK string
	var oldest time.Time
	found := false
	for k, c := range l.clients {
		if skipBlocked && now.Before(c.blockedUntil) {
			continue
		}
		if !found || c.seen.Before(oldest) {
			found = true
			oldest = c.seen
			oldestK = k
		}
	}
	return oldestK, found
}

func prune(ts []time.Time, cutoff time.Time) []time.Time {
	i := 0
	for i < len(ts) && !ts[i].After(cutoff) {
		i++
	}
	return ts[i:]
}

// Blocked 返回该 IP 是否处于冷却期及剩余时间。
func (l *Limiter) Blocked(ip string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.clients[Key(ip)]
	if c == nil {
		return false, 0
	}
	now := l.now()
	if now.Before(c.blockedUntil) {
		return true, c.blockedUntil.Sub(now)
	}
	return false, 0
}

// AllowRequest 记录一次请求，超过每分钟上限返回 false。
func (l *Limiter) AllowRequest(ip string) bool {
	return l.allow(ip, func(c *client) *[]time.Time { return &c.reqs }, l.cfg.RequestsPerMin)
}

// AllowUpload 记录一次上传，超过每分钟上限返回 false。
func (l *Limiter) AllowUpload(ip string) bool {
	return l.allow(ip, func(c *client) *[]time.Time { return &c.uploads }, l.cfg.UploadsPerMin)
}

func (l *Limiter) allow(ip string, sel func(*client) *[]time.Time, max int) bool {
	if max <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.get(Key(ip))
	now := l.now()
	ts := sel(c)
	*ts = prune(*ts, now.Add(-time.Minute))
	if len(*ts) >= max {
		return false
	}
	*ts = append(*ts, now)
	return true
}

// Fail 记录一次鉴权失败；窗口内达到上限则进入冷却，返回是否已进入冷却。
func (l *Limiter) Fail(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.get(Key(ip))
	now := l.now()
	c.fails = prune(c.fails, now.Add(-l.cfg.AuthFailWindow))
	c.fails = append(c.fails, now)
	if len(c.fails) >= l.cfg.AuthFailMax {
		c.blockedUntil = now.Add(l.cfg.Cooldown)
		c.fails = nil
		return true
	}
	return false
}

// Sweep 清理已空闲的条目，防止内存增长。
func (l *Limiter) Sweep() {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for k, c := range l.clients {
		c.fails = prune(c.fails, now.Add(-l.cfg.AuthFailWindow))
		c.reqs = prune(c.reqs, now.Add(-time.Minute))
		c.uploads = prune(c.uploads, now.Add(-time.Minute))
		if len(c.fails) == 0 && len(c.reqs) == 0 && len(c.uploads) == 0 && !now.Before(c.blockedUntil) {
			delete(l.clients, k)
		}
	}
}
