package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T, lim Limits) *Store {
	t.Helper()
	s, err := Open(t.TempDir(), lim)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func addFile(t *testing.T, s *Store, space string, size int, thumb bool) Item {
	t.Helper()
	tmp := s.NewTmpPath("")
	if err := os.WriteFile(tmp, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	nf := NewFile{TmpPath: tmp, Kind: "file", Filename: "a.bin", MimeType: "application/octet-stream", Size: int64(size), Device: "t"}
	if thumb {
		nf.ThumbTmpPath = s.NewTmpPath(".jpg")
		os.WriteFile(nf.ThumbTmpPath, []byte("jpg"), 0o600)
		nf.Kind = "image"
	}
	it, _, err := s.AddFile(space, nf)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

func countFiles(t *testing.T, root string) int {
	n := 0
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

func TestEvictByCountDeletesFiles(t *testing.T) {
	s := open(t, Limits{MaxItems: 3, MaxSpaceBytes: 1 << 30})
	var first Item
	for i := 0; i < 5; i++ {
		it := addFile(t, s, "sp", 10, true)
		if i == 0 {
			first = it
		}
	}
	st, _ := s.Stat("sp")
	if st.ItemCount != 3 {
		t.Fatalf("count=%d", st.ItemCount)
	}
	if _, err := os.Stat(s.BlobPath(first.BlobRelPath)); !os.IsNotExist(err) {
		t.Error("最旧条目的原文件应被删除")
	}
	if n := countFiles(t, s.blobs); n != 6 {
		t.Errorf("blobs 文件数=%d, want 6(3 原文件+3 缩略图)", n)
	}
}

func TestEvictByBytes(t *testing.T) {
	s := open(t, Limits{MaxItems: 100, MaxSpaceBytes: 100})
	for i := 0; i < 5; i++ {
		addFile(t, s, "sp", 40, false)
	}
	st, _ := s.Stat("sp")
	if st.ItemCount != 2 || st.UsedBytes != 80 {
		t.Fatalf("%+v", st)
	}
	if n := countFiles(t, s.blobs); n != 2 {
		t.Errorf("files=%d", n)
	}
}

func TestDeleteClearAndIsolation(t *testing.T) {
	s := open(t, Limits{MaxItems: 100, MaxSpaceBytes: 1 << 30})
	a := addFile(t, s, "A", 5, true)
	b := addFile(t, s, "B", 5, false)
	if _, err := s.Get("B", a.ID); err != ErrNotFound {
		t.Error("跨空间读取应 NotFound")
	}
	if _, err := s.Delete("B", a.ID); err != ErrNotFound {
		t.Error("跨空间删除应 NotFound")
	}
	if _, err := s.Delete("A", a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.BlobPath(a.BlobRelPath)); !os.IsNotExist(err) {
		t.Error("删除应移除原文件")
	}
	if _, err := os.Stat(s.BlobPath(a.ThumbRelPath)); !os.IsNotExist(err) {
		t.Error("删除应移除缩略图")
	}
	addFile(t, s, "A", 5, true)
	if _, err := s.Clear("A"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.blobs, "A")); !os.IsNotExist(err) {
		t.Error("清空应移除空间目录")
	}
	if _, err := s.Get("B", b.ID); err != nil {
		t.Error("清空 A 不应影响 B")
	}
}

func TestRevisionAndList(t *testing.T) {
	s := open(t, Limits{MaxItems: 100, MaxSpaceBytes: 1 << 30})
	st0, _ := s.EnsureSpace("sp")
	for _, tx := range []string{"hello world", "100%_done", "other"} {
		if _, _, err := s.AddText("sp", tx, "dev"); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := s.Stat("sp")
	if st.Revision <= st0.Revision || st.ItemCount != 3 {
		t.Fatalf("%+v %+v", st0, st)
	}
	items, more, _, _ := s.List("sp", ListQuery{Limit: 2})
	if len(items) != 2 || !more || items[0].ID < items[1].ID {
		t.Fatalf("分页/排序异常 %+v", items)
	}
	items, more, _, _ = s.List("sp", ListQuery{BeforeID: items[1].ID})
	if len(items) != 1 || more {
		t.Fatalf("before_id: %+v", items)
	}
	items, _, _, _ = s.List("sp", ListQuery{SinceID: 1})
	if len(items) != 2 {
		t.Fatalf("since_id: %d", len(items))
	}
	items, _, _, _ = s.List("sp", ListQuery{Query: "100%_"})
	if len(items) != 1 || !strings.Contains(items[0].TextContent, "100%_") {
		t.Fatalf("LIKE 转义: %+v", items)
	}
	items, _, _, _ = s.List("sp", ListQuery{Query: "%"})
	if len(items) != 1 {
		t.Fatal("% 应按字面匹配")
	}
}

func TestOrphanCleanupOnOpen(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, Limits{MaxItems: 10, MaxSpaceBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	it := addFile(t, s, "sp", 5, false)
	orphan := filepath.Join(dir, "blobs", "sp", "orig", "9999")
	os.WriteFile(orphan, []byte("x"), 0o600)
	os.WriteFile(filepath.Join(dir, "tmp", "left"), []byte("x"), 0o600)
	s.Close()
	s, err = Open(dir, Limits{MaxItems: 10, MaxSpaceBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Error("孤儿文件应被清理")
	}
	if _, err := os.Stat(filepath.Join(dir, "tmp", "left")); !os.IsNotExist(err) {
		t.Error("tmp 应被清空")
	}
	if _, err := os.Stat(s.BlobPath(it.BlobRelPath)); err != nil {
		t.Error("正常文件不应被删除")
	}
}

func TestSweepTmpAndCheckpoint(t *testing.T) {
	s := open(t, Limits{MaxItems: 10, MaxSpaceBytes: 1 << 30})
	old := s.NewTmpPath("")
	if err := os.WriteFile(old, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	fresh := s.NewTmpPath("")
	if err := os.WriteFile(fresh, []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.SweepTmp(10 * time.Minute)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("过期临时文件应删除")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal(err)
	}
	s.Checkpoint()
	if _, err := s.Stat("sp"); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(s.blobs, "sp", "orig", "9999")
	if err := os.MkdirAll(filepath.Dir(orphan), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphan, []byte("z"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepOrphans(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatal("运行中的孤儿文件应被删除")
	}
}

func TestGlobalCap(t *testing.T) {
	s := open(t, Limits{MaxItems: 10, MaxSpaceBytes: 1 << 30, GlobalMaxBytes: 15})
	if _, _, err := s.AddText("a", "0123456789", "d"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AddText("b", "0123456789", "d"); err != ErrStorageFull {
		t.Fatalf("err=%v", err)
	}
}
