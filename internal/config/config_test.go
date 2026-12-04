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
