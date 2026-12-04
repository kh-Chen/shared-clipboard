// Package store 封装 SQLite 元数据与 blobs 文件目录，负责配额淘汰与无孤儿清理。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

var (
	ErrNotFound    = errors.New("not found")
	ErrStorageFull = errors.New("storage full")
)

type Limits struct {
	MaxItems       int
	MaxSpaceBytes  int64
	GlobalMaxBytes int64
}

type Item struct {
	ID          int64  `json:"id"`
	Kind        string `json:"kind"`
	TextContent string `json:"text_content,omitempty"`
	Filename    string `json:"filename,omitempty"`
	MimeType    string `json:"mime_type"`
	SizeBytes   int64  `json:"size_bytes"`
	HasThumb    bool   `json:"has_thumb"`
	ImageWidth  int    `json:"image_width,omitempty"`
	ImageHeight int    `json:"image_height,omitempty"`
	DeviceLabel string `json:"device_label"`
	CreatedAt   int64  `json:"created_at"`

	BlobRelPath  string `json:"-"`
	ThumbRelPath string `json:"-"`
}

type SpaceStat struct {
	ItemCount int   `json:"item_count"`
	UsedBytes int64 `json:"used_bytes"`
	Revision  int64 `json:"revision"`
}

type NewFile struct {
	TmpPath      string
	ThumbTmpPath string
	Kind         string
	Filename     string
	MimeType     string
	Size         int64
	Width        int
	Height       int
	Device       string
}

type ListQuery struct {
	Limit    int
	BeforeID int64
	SinceID  int64
	Query    string
}

type Store struct {
	db      *sql.DB
	dir     string
	blobs   string
	tmp     string
	limits  Limits
	writeMu sync.Mutex
	now     func() time.Time
}

const schema = `
CREATE TABLE IF NOT EXISTS spaces (
    space_id    TEXT PRIMARY KEY,
    revision    INTEGER NOT NULL DEFAULT 1,
    updated_at  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS items (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    space_id        TEXT    NOT NULL,
    kind            TEXT    NOT NULL CHECK (kind IN ('text', 'image', 'file')),
    text_content    TEXT,
    filename        TEXT,
    mime_type       TEXT    NOT NULL,
    size_bytes      INTEGER NOT NULL,
    blob_rel_path   TEXT,
    thumb_rel_path  TEXT,
    image_width     INTEGER,
    image_height    INTEGER,
    device_label    TEXT    NOT NULL,
    created_at      INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_items_space_id_desc ON items (space_id, id DESC);
`

// Open 初始化目录、数据库与 schema，清空 tmp/ 并清理孤儿文件。
func Open(dataDir string, lim Limits) (*Store, error) {
	s := &Store{dir: dataDir, blobs: filepath.Join(dataDir, "blobs"), tmp: filepath.Join(dataDir, "tmp"), limits: lim, now: time.Now}
	if err := os.MkdirAll(s.blobs, 0o700); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(s.tmp); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.tmp, 0o700); err != nil {
		return nil, err
	}
	// cache_size(-1024) = 每连接约 1MB 页缓存。wal_autocheckpoint(200) 约 800KB 就尝试回写，避免 WAL 无限涨。
	dsn := "file:" + filepath.Join(dataDir, "meta.db") + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-1024)&_pragma=wal_autocheckpoint(200)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(30 * time.Minute)
	db.SetConnMaxIdleTime(2 * time.Minute)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("初始化数据库: %w", err)
	}
	s.db = db
	if err := s.cleanOrphans(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Ping 用短查询确认数据库还能响应。供健康检查使用。
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Checkpoint 尝试把 WAL 被动回写，失败忽略（不阻塞请求）。
func (s *Store) Checkpoint() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var busy, logN, ckpt int
	_ = s.db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`).Scan(&busy, &logN, &ckpt)
}

// SweepTmp 删除超过 maxAge 仍留在 tmp/ 的文件。上传请求的读超时是 2 分钟，10 分钟以上视为泄漏。
func (s *Store) SweepTmp(maxAge time.Duration) {
	ents, err := os.ReadDir(s.tmp)
	if err != nil {
		return
	}
	cutoff := s.now().Add(-maxAge)
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(s.tmp, e.Name()))
		}
	}
}

// SweepOrphans 在写锁下清理不被数据库引用的 blobs。与正在提交的写入互斥，不会删掉刚放入、尚未提交的文件。
func (s *Store) SweepOrphans() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.cleanOrphans()
}

// NewTmpPath 返回 tmp/ 下的唯一临时文件路径。
func (s *Store) NewTmpPath(suffix string) string {
	return filepath.Join(s.tmp, uuid.NewString()+suffix)
}

func (s *Store) TmpDir() string { return s.tmp }

// BlobPath 将 DB 中的相对路径转为磁盘绝对路径。
func (s *Store) BlobPath(rel string) string { return filepath.Join(s.blobs, filepath.FromSlash(rel)) }

func (s *Store) cleanOrphans() error {
	known := map[string]bool{}
	rows, err := s.db.Query(`SELECT blob_rel_path, thumb_rel_path FROM items`)
	if err != nil {
		return err
	}
	scanErr := func() error {
		defer rows.Close()
		for rows.Next() {
			var b, t sql.NullString
			if err := rows.Scan(&b, &t); err != nil {
				return err
			}
			if b.Valid {
				known[filepath.Clean(s.BlobPath(b.String))] = true
			}
			if t.Valid {
				known[filepath.Clean(s.BlobPath(t.String))] = true
			}
		}
		return rows.Err()
	}()
	if scanErr != nil {
		return scanErr
	}
	return filepath.WalkDir(s.blobs, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() && !known[filepath.Clean(p)] {
			_ = os.Remove(p)
		}
		return nil
	})
}

func (s *Store) stat(q interface {
	QueryRow(string, ...any) *sql.Row
}, space string) (SpaceStat, error) {
	st := SpaceStat{Revision: 1}
	err := q.QueryRow(`SELECT revision FROM spaces WHERE space_id=?`, space).Scan(&st.Revision)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return st, err
	}
	err = q.QueryRow(`SELECT COUNT(*), COALESCE(SUM(size_bytes),0) FROM items WHERE space_id=?`, space).Scan(&st.ItemCount, &st.UsedBytes)
	return st, err
}

func (s *Store) Stat(space string) (SpaceStat, error) { return s.stat(s.db, space) }

// EnsureSpace 为已通过白名单的 key 初始化空间行。
func (s *Store) EnsureSpace(space string) (SpaceStat, error) {
	s.writeMu.Lock()
	_, err := s.db.Exec(`INSERT INTO spaces(space_id, revision, updated_at) VALUES(?,1,?) ON CONFLICT(space_id) DO NOTHING`, space, s.now().UnixMilli())
	s.writeMu.Unlock()
	if err != nil {
		return SpaceStat{}, err
	}
	return s.Stat(space)
}

func bump(tx *sql.Tx, space string, nowMs int64) error {
	_, err := tx.Exec(`INSERT INTO spaces(space_id, revision, updated_at) VALUES(?,2,?)
ON CONFLICT(space_id) DO UPDATE SET revision=revision+1, updated_at=excluded.updated_at`, space, nowMs)
	return err
}

func (s *Store) AddText(space, text, device string) (Item, SpaceStat, error) {
	return s.add(space, Item{Kind: "text", TextContent: text, MimeType: "text/plain;charset=utf-8", SizeBytes: int64(len(text)), DeviceLabel: device}, nil)
}

func (s *Store) AddFile(space string, f NewFile) (Item, SpaceStat, error) {
	it := Item{Kind: f.Kind, Filename: f.Filename, MimeType: f.MimeType, SizeBytes: f.Size, ImageWidth: f.Width, ImageHeight: f.Height, DeviceLabel: f.Device}
	return s.add(space, it, &f)
}

type evicted struct {
	id          int64
	size        int64
	blob, thumb sql.NullString
}

func (s *Store) add(space string, it Item, f *NewFile) (Item, SpaceStat, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if s.limits.GlobalMaxBytes > 0 {
		var total int64
		if err := s.db.QueryRow(`SELECT COALESCE(SUM(size_bytes),0) FROM items`).Scan(&total); err != nil {
			return Item{}, SpaceStat{}, err
		}
		if total+it.SizeBytes > s.limits.GlobalMaxBytes {
			return Item{}, SpaceStat{}, ErrStorageFull
		}
	}

	now := s.now().UnixMilli()
	it.CreatedAt = now
	tx, err := s.db.Begin()
	if err != nil {
		return Item{}, SpaceStat{}, err
	}
	var placed []string
	fail := func(err error) (Item, SpaceStat, error) {
		tx.Rollback()
		for _, p := range placed {
			os.Remove(p)
		}
		return Item{}, SpaceStat{}, err
	}

	var text, filename sql.NullString
	var w, h sql.NullInt64
	if it.Kind == "text" {
		text = sql.NullString{String: it.TextContent, Valid: true}
	} else {
		filename = sql.NullString{String: it.Filename, Valid: true}
		if it.ImageWidth > 0 {
			w = sql.NullInt64{Int64: int64(it.ImageWidth), Valid: true}
			h = sql.NullInt64{Int64: int64(it.ImageHeight), Valid: true}
		}
	}
	res, err := tx.Exec(`INSERT INTO items(space_id,kind,text_content,filename,mime_type,size_bytes,image_width,image_height,device_label,created_at)
VALUES(?,?,?,?,?,?,?,?,?,?)`, space, it.Kind, text, filename, it.MimeType, it.SizeBytes, w, h, it.DeviceLabel, now)
	if err != nil {
		return fail(err)
	}
	it.ID, _ = res.LastInsertId()

	if f != nil {
		it.BlobRelPath = fmt.Sprintf("%s/orig/%d", space, it.ID)
		if err := s.place(f.TmpPath, it.BlobRelPath, &placed); err != nil {
			return fail(err)
		}
		if f.ThumbTmpPath != "" {
			it.ThumbRelPath = fmt.Sprintf("%s/thumb/%d.jpg", space, it.ID)
			if err := s.place(f.ThumbTmpPath, it.ThumbRelPath, &placed); err != nil {
				return fail(err)
			}
			it.HasThumb = true
		}
		var tp sql.NullString
		if it.ThumbRelPath != "" {
			tp = sql.NullString{String: it.ThumbRelPath, Valid: true}
		}
		if _, err := tx.Exec(`UPDATE items SET blob_rel_path=?, thumb_rel_path=? WHERE id=?`, it.BlobRelPath, tp, it.ID); err != nil {
			return fail(err)
		}
	}

	var count int
	var sum int64
	if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(SUM(size_bytes),0) FROM items WHERE space_id=?`, space).Scan(&count, &sum); err != nil {
		return fail(err)
	}
	// 只保留待删行，不把整个空间的条目装进内存。新插入的 id 最大，按旧逻辑也不会被自己淘汰。
	var gone []evicted
	if count > s.limits.MaxItems || sum > s.limits.MaxSpaceBytes {
		rows, err := tx.Query(`SELECT id,size_bytes,blob_rel_path,thumb_rel_path FROM items WHERE space_id=? AND id<>? ORDER BY id ASC`, space, it.ID)
		if err != nil {
			return fail(err)
		}
		for rows.Next() {
			if count <= s.limits.MaxItems && sum <= s.limits.MaxSpaceBytes {
				break
			}
			var e evicted
			if err := rows.Scan(&e.id, &e.size, &e.blob, &e.thumb); err != nil {
				rows.Close()
				return fail(err)
			}
			gone = append(gone, e)
			count--
			sum -= e.size
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fail(err)
		}
		rows.Close()
		for _, e := range gone {
			if _, err := tx.Exec(`DELETE FROM items WHERE id=? AND space_id=?`, e.id, space); err != nil {
				return fail(err)
			}
		}
	}
	if err := bump(tx, space, now); err != nil {
		return fail(err)
	}
	st, err := s.stat(tx, space)
	if err != nil {
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	for _, e := range gone {
		s.removeRel(e.blob)
		s.removeRel(e.thumb)
	}
	return it, st, nil
}

func (s *Store) place(tmp, rel string, placed *[]string) error {
	dst := s.BlobPath(rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	*placed = append(*placed, dst)
	return nil
}

func (s *Store) removeRel(n sql.NullString) {
	if n.Valid && n.String != "" {
		os.Remove(s.BlobPath(n.String))
	}
}

func scanItem(sc interface{ Scan(...any) error }) (Item, error) {
	var it Item
	var text, fn, blob, thumb sql.NullString
	var w, h sql.NullInt64
	if err := sc.Scan(&it.ID, &it.Kind, &text, &fn, &it.MimeType, &it.SizeBytes, &blob, &thumb, &w, &h, &it.DeviceLabel, &it.CreatedAt); err != nil {
		return it, err
	}
	it.TextContent, it.Filename = text.String, fn.String
	it.BlobRelPath, it.ThumbRelPath = blob.String, thumb.String
	it.HasThumb = thumb.Valid && thumb.String != ""
	it.ImageWidth, it.ImageHeight = int(w.Int64), int(h.Int64)
	return it, nil
}

const itemCols = `id,kind,text_content,filename,mime_type,size_bytes,blob_rel_path,thumb_rel_path,image_width,image_height,device_label,created_at`

func (s *Store) Get(space string, id int64) (Item, error) {
	it, err := scanItem(s.db.QueryRow(`SELECT `+itemCols+` FROM items WHERE id=? AND space_id=?`, id, space))
	if errors.Is(err, sql.ErrNoRows) {
		return it, ErrNotFound
	}
	return it, err
}

func likeEscape(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

func (s *Store) List(space string, q ListQuery) ([]Item, bool, SpaceStat, error) {
	if q.Limit <= 0 {
		q.Limit = 30
	}
	if q.Limit > 100 {
		q.Limit = 100
	}
	sql := `SELECT ` + itemCols + ` FROM items WHERE space_id=?`
	args := []any{space}
	if q.BeforeID > 0 {
		sql += ` AND id<?`
		args = append(args, q.BeforeID)
	}
	if q.SinceID > 0 {
		sql += ` AND id>?`
		args = append(args, q.SinceID)
	}
	if q.Query != "" {
		sql += ` AND (text_content LIKE ? ESCAPE '\' OR filename LIKE ? ESCAPE '\')`
		p := likeEscape(q.Query)
		args = append(args, p, p)
	}
	sql += ` ORDER BY id DESC LIMIT ?`
	args = append(args, q.Limit+1)
	rows, err := s.db.Query(sql, args...)
	if err != nil {
		return nil, false, SpaceStat{}, err
	}
	defer rows.Close()
	items := []Item{}
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, false, SpaceStat{}, err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, false, SpaceStat{}, err
	}
	more := len(items) > q.Limit
	if more {
		items = items[:q.Limit]
	}
	st, err := s.Stat(space)
	return items, more, st, err
}

func (s *Store) Delete(space string, id int64) (SpaceStat, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return SpaceStat{}, err
	}
	defer tx.Rollback()
	var blob, thumb sql.NullString
	err = tx.QueryRow(`SELECT blob_rel_path, thumb_rel_path FROM items WHERE id=? AND space_id=?`, id, space).Scan(&blob, &thumb)
	if errors.Is(err, sql.ErrNoRows) {
		return SpaceStat{}, ErrNotFound
	}
	if err != nil {
		return SpaceStat{}, err
	}
	if _, err := tx.Exec(`DELETE FROM items WHERE id=? AND space_id=?`, id, space); err != nil {
		return SpaceStat{}, err
	}
	if err := bump(tx, space, s.now().UnixMilli()); err != nil {
		return SpaceStat{}, err
	}
	st, err := s.stat(tx, space)
	if err != nil {
		return SpaceStat{}, err
	}
	if err := tx.Commit(); err != nil {
		return SpaceStat{}, err
	}
	s.removeRel(blob)
	s.removeRel(thumb)
	return st, nil
}

func (s *Store) Clear(space string) (SpaceStat, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return SpaceStat{}, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM items WHERE space_id=?`, space); err != nil {
		return SpaceStat{}, err
	}
	if err := bump(tx, space, s.now().UnixMilli()); err != nil {
		return SpaceStat{}, err
	}
	st, err := s.stat(tx, space)
	if err != nil {
		return SpaceStat{}, err
	}
	if err := tx.Commit(); err != nil {
		return SpaceStat{}, err
	}
	_ = os.RemoveAll(filepath.Join(s.blobs, space))
	return st, nil
}
