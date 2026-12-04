// Package server 提供挂载在 Prefix（默认 /clip）下的 HTTP 路由、中间件与 API。
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/kh-chen/shared-clipboard/internal/auth"
	"github.com/kh-chen/shared-clipboard/internal/config"
	"github.com/kh-chen/shared-clipboard/internal/store"
)

// Prefix 是对外路径前缀（有前导斜杠，无尾斜杠；空串表示挂在根路径）。
// 构建时可用 -ldflags "-X github.com/kh-chen/shared-clipboard/internal/server.Prefix=/xxx" 覆盖，
// 必须与前端构建的 BASE_PATH 一致（Dockerfile 的 BASE_PATH 构建参数会同时设置两者）。
var Prefix = "/clip"

func init() { Prefix = normalizePrefix(Prefix) }

func normalizePrefix(p string) string {
	p = strings.Trim(strings.TrimSpace(p), "/")
	if p == "" {
		return ""
	}
	return "/" + p
}

const pageCSP = "default-src 'self'; img-src 'self' blob:; style-src 'self' 'unsafe-inline'; script-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'"

type Server struct {
	cfg     *config.Config
	store   *store.Store
	wl      *auth.Whitelist
	lim     *auth.Limiter
	static  fs.FS
	logger  *log.Logger
	handler http.Handler
}

type ctxKey struct{}

type reqInfo struct{ space string }

func New(cfg *config.Config, st *store.Store, static fs.FS, logger *log.Logger) *Server {
	s := &Server{
		cfg:    cfg,
		store:  st,
		wl:     auth.NewWhitelist(cfg.KeyHashes),
		static: static,
		logger: logger,
		lim: auth.NewLimiter(auth.LimiterConfig{
			AuthFailMax:    cfg.RateLimit.AuthFailMax,
			AuthFailWindow: time.Duration(cfg.RateLimit.AuthFailWindowS) * time.Second,
			Cooldown:       time.Duration(cfg.RateLimit.CooldownS) * time.Second,
			RequestsPerMin: cfg.RateLimit.RequestsPerMin,
			UploadsPerMin:  cfg.RateLimit.UploadsPerMin,
		}),
	}
	mux := http.NewServeMux()
	if Prefix != "" {
		mux.HandleFunc("GET "+Prefix, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, Prefix+"/", http.StatusMovedPermanently)
		})
	}
	mux.HandleFunc("GET "+Prefix+"/api/healthz", s.healthz)
	v1 := Prefix + "/api/v1"
	mux.HandleFunc("GET "+v1+"/space", s.authed(s.getSpace))
	mux.HandleFunc("GET "+v1+"/items", s.authed(s.listItems))
	mux.HandleFunc("POST "+v1+"/items/text", s.authed(s.postText))
	mux.HandleFunc("POST "+v1+"/items/file", s.authed(s.postFile))
	mux.HandleFunc("GET "+v1+"/items/{id}/thumb", s.authed(s.getThumb))
	mux.HandleFunc("GET "+v1+"/items/{id}/blob", s.authed(s.getBlob))
	mux.HandleFunc("DELETE "+v1+"/items/{id}", s.authed(s.deleteItem))
	mux.HandleFunc("DELETE "+v1+"/items", s.authed(s.clearItems))
	mux.HandleFunc("GET "+Prefix+"/{path...}", s.serveStatic)
	s.handler = s.middleware(mux)
	return s
}

func (s *Server) Handler() http.Handler { return s.handler }

// RunSweeper 周期性清理限流器内存，ctx 结束后退出。
func (s *Server) RunSweeper(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.lim.Sweep()
		}
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(c int) {
	w.status = c
	w.ResponseWriter.WriteHeader(c)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// middleware 统一设置安全响应头并输出脱敏访问日志（不含 key、查询串与正文）。
func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		info := &reqInfo{}
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, info))
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", pageCSP)
		h.Set("X-Frame-Options", "DENY")
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Printf("panic: %v", rec)
				if sw.status == 0 {
					writeErr(sw, 500, "INTERNAL", "服务器内部错误")
				}
			}
			sp := info.space
			if len(sp) > 8 {
				sp = sp[:8]
			}
			if sp == "" {
				sp = "-"
			}
			s.logger.Printf("%s %s %d %dB %s space=%s ip=%s", r.Method, r.URL.Path, sw.status, sw.bytes, time.Since(start).Round(time.Millisecond), sp, clientIP(r, s.cfg.TrustedNets))
		}()
		next.ServeHTTP(sw, r)
	})
}

// clientIP 仅在请求来自本机回环或 trusted_proxies 网段（反代）时信任 X-Real-IP，防止伪造头绕过限流。
func clientIP(r *http.Request, trusted []*net.IPNet) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || inNets(ip, trusted)) {
		if xr := strings.TrimSpace(r.Header.Get("X-Real-IP")); net.ParseIP(xr) != nil {
			return xr
		}
	}
	return host
}

func inNets(ip net.IP, nets []*net.IPNet) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

type errBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	var b errBody
	b.Error.Code, b.Error.Message = code, msg
	writeJSON(w, status, b)
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

type authedHandler func(w http.ResponseWriter, r *http.Request, space, ip string)

func (s *Server) authed(h authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r, s.cfg.TrustedNets)
		if blocked, wait := s.lim.Blocked(ip); blocked {
			tooMany(w, wait, "鉴权失败次数过多，请稍后再试")
			return
		}
		if !s.lim.AllowRequest(ip) {
			tooMany(w, time.Minute, "请求过于频繁，请稍后再试")
			return
		}
		key, err := auth.DecodeHeader(r.Header.Get(auth.HeaderName))
		var space string
		ok := false
		if err == nil {
			space, ok = s.wl.Lookup(key)
		}
		if !ok {
			s.lim.Fail(ip)
			writeErr(w, 401, "INVALID_KEY", "访问口令无效或未授权")
			return
		}
		if info, _ := r.Context().Value(ctxKey{}).(*reqInfo); info != nil {
			info.space = space
		}
		h(w, r, space, ip)
	}
}

func tooMany(w http.ResponseWriter, wait time.Duration, msg string) {
	secs := int(wait.Seconds()) + 1
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeErr(w, 429, "RATE_LIMITED", msg)
}

func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request) {
	p := path.Clean("/" + r.PathValue("path"))
	if strings.HasPrefix(p, "/api/") || p == "/api" {
		writeErr(w, 404, "NOT_FOUND", "接口不存在")
		return
	}
	name := strings.TrimPrefix(p, "/")
	if name == "" {
		name = "index.html"
	}
	f, err := s.static.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		http.NotFound(w, r)
		return
	}
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		data, _ := io.ReadAll(f)
		w.Header().Set("Content-Type", mimeFor(name))
		w.Write(data)
		return
	}
	w.Header().Set("Content-Type", mimeFor(name))
	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, name, time.Time{}, rs)
}

func mimeFor(name string) string {
	switch path.Ext(name) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".webmanifest":
		return "application/manifest+json"
	case ".svg":
		return "image/svg+xml"
	}
	if m := mime.TypeByExtension(path.Ext(name)); m != "" {
		return m
	}
	return "application/octet-stream"
}

func isMaxBytes(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}
