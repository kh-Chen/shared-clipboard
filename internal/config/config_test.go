package config

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseKeys(t *testing.T) {
	sum := sha256.Sum256([]byte("abc"))
	hexs := hex.EncodeToString(sum[:])
	hs, plain, err := ParseKeys([]string{"abc", "sha256:" + hexs, "sha256:" + strings.ToUpper(hexs), "other"})
	if err != nil || len(hs) != 2 || plain != 2 {
		t.Fatalf("hs=%d plain=%d err=%v", len(hs), plain, err)
	}
	if hs[0] != sum {
		t.Error("明文与摘要应得到同一哈希")
	}
	for _, bad := range []string{"", "sha256:zz", "sha256:abcd"} {
		if _, _, err := ParseKeys([]string{bad}); err == nil {
			t.Errorf("%q 应报错", bad)
		}
	}
}

func TestClampHardLimits(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	os.WriteFile(p, []byte(strings.Join([]string{
		"keys: [k]",
		"limits:",
		"  text_max_bytes: 99999999",
		"  file_max_bytes: 999999999",
		"  max_items: 999999",
		"  max_space_bytes: 999999999999",
		"  max_image_pixels: 50000000",
	}, "\n")), 0o600)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Limits.TextMaxBytes != 256<<10 || c.Limits.FileMaxBytes != 32<<20 || c.Limits.MaxItems != 2000 ||
		c.Limits.MaxSpaceBytes != 2<<30 || c.Limits.MaxImagePixels != 24_000_000 {
		t.Fatalf("%+v", c.Limits)
	}
	if len(c.Warnings) != 5 {
		t.Fatalf("warnings=%q", c.Warnings)
	}
	if Default().Limits.MaxImagePixels != 20_000_000 {
		t.Fatalf("default pixels=%d", Default().Limits.MaxImagePixels)
	}
	os.WriteFile(p, []byte("keys: [k]\nlimits:\n  max_image_pixels: 0\n"), 0o600)
	c, err = Load(p)
	if err != nil || c.Limits.MaxImagePixels != 0 || len(c.Warnings) != 0 {
		t.Fatalf("显式 0 应保留: %+v %v", c, err)
	}
}

func TestLoadRejectsEmptyWhitelist(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	os.WriteFile(p, []byte("listen: 127.0.0.1:1\ndata_dir: /tmp/x\nkeys: []\n"), 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "白名单") {
		t.Fatalf("空白名单应拒绝启动: %v", err)
	}
	os.WriteFile(p, []byte("keys: [k]\nlimits:\n  max_items: 7\n"), 0o600)
	c, err := Load(p)
	if err != nil || c.Limits.MaxItems != 7 || c.Limits.FileMaxBytes != 5*1024*1024 || len(c.KeyHashes) != 1 {
		t.Fatalf("%+v %v", c, err)
	}
}
