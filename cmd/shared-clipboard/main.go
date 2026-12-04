package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/kh-chen/shared-clipboard/internal/config"
	"github.com/kh-chen/shared-clipboard/internal/server"
	"github.com/kh-chen/shared-clipboard/internal/store"
	"github.com/kh-chen/shared-clipboard/internal/webui"
)

var version = "dev"

func usage() {
	fmt.Fprintln(os.Stderr, `用法:
  shared-clipboard serve [-config /etc/shared-clipboard/config.yaml]
  shared-clipboard hash-key [key]     生成白名单摘要（省略 key 时从标准输入读取）
  shared-clipboard healthcheck [url]  探测 <前缀>/api/healthz（供容器 HEALTHCHECK 使用）
  shared-clipboard version`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "serve":
		serve(os.Args[2:])
	case "hash-key":
		hashKey(os.Args[2:])
	case "healthcheck":
		healthcheck(os.Args[2:])
	case "version":
		fmt.Println(version)
	default:
		usage()
	}
}

func hashKey(args []string) {
	var key string
	if len(args) > 0 {
		key = args[0]
	} else {
		if fi, _ := os.Stdin.Stat(); fi != nil && fi.Mode()&os.ModeCharDevice != 0 {
			fmt.Fprint(os.Stderr, "输入 key 后回车（key 将按原样哈希，不去除空格）: ")
		}
		line, err := bufio.NewReader(io.LimitReader(os.Stdin, 1<<20)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			log.Fatal(err)
		}
		key = strings.TrimRight(line, "\r\n")
	}
	if key == "" {
		log.Fatal("key 不能为空")
	}
	sum := sha256.Sum256([]byte(key))
	fmt.Println("sha256:" + hex.EncodeToString(sum[:]))
}

func healthcheck(args []string) {
	url := "http://127.0.0.1:8080" + server.Prefix + "/api/healthz"
	if len(args) > 0 {
		url = args[0]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	client := &http.Client{
		Timeout: 3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "healthz 返回", resp.Status)
		os.Exit(1)
	}
}

func serve(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	cfgPath := fs.String("config", "/etc/shared-clipboard/config.yaml", "配置文件路径")
	fs.Parse(args)

	logger := log.New(os.Stderr, "", log.LstdFlags)
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		logger.Fatal(err)
	}
	for _, w := range cfg.Warnings {
		logger.Printf("警告: %s", w)
	}
	st, err := store.Open(cfg.DataDir, store.Limits{
		MaxItems: cfg.Limits.MaxItems, MaxSpaceBytes: cfg.Limits.MaxSpaceBytes, GlobalMaxBytes: cfg.Limits.GlobalMaxBytes,
	})
	if err != nil {
		logger.Fatal(err)
	}
	defer st.Close()

	srv := server.New(cfg, st, webui.FS(), logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go srv.RunSweeper(ctx)

	hs := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ErrorLog:          logger,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		hs.Shutdown(sctx)
	}()
	logger.Printf("shared-clipboard %s 启动：监听 %s，页面 %s/，白名单 key %d 个，数据目录 %s",
		version, cfg.Listen, server.Prefix, len(cfg.KeyHashes), cfg.DataDir)
	if cfg.PlaintextKeys > 0 {
		logger.Printf("警告：配置中有 %d 个明文 key，建议改用 `shared-clipboard hash-key` 生成的 sha256: 摘要", cfg.PlaintextKeys)
	}
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Fatal(err)
	}
}
