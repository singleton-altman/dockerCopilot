package composefile

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 回收站清空：olderThan=0 清空全部；olderThan>0 只清理过期条目。
func TestPurgeTrashAll(t *testing.T) {
	store := newStore(t)
	if _, err := store.Save("a.yaml", validCompose); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save("b.yaml", validCompose); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("a.yaml"); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("b.yaml"); err != nil {
		t.Fatal(err)
	}
	items, err := store.ListTrash()
	if err != nil || len(items) != 2 {
		t.Fatalf("回收站应有 2 项, got %d, err=%v", len(items), err)
	}

	removed, err := store.PurgeTrash(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 2 {
		t.Fatalf("应删除 2 项, got %d", len(removed))
	}
	items, _ = store.ListTrash()
	if len(items) != 0 {
		t.Fatalf("清空后回收站应为空, got %d", len(items))
	}
}

func TestPurgeTrashOnlyExpired(t *testing.T) {
	store := newStore(t)
	if _, err := store.Save("old.yaml", validCompose); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save("new.yaml", validCompose); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("old.yaml"); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("new.yaml"); err != nil {
		t.Fatal(err)
	}

	// 把其中一个回收站条目的 mtime 调老
	trashDir := filepath.Join(store.Dir(), trashDirName)
	entries, err := os.ReadDir(trashDir)
	if err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-48 * time.Hour)
	for _, e := range entries {
		if len(e.Name()) > 9 && e.Name()[:9] == "old.yaml." {
			if err := os.Chtimes(filepath.Join(trashDir, e.Name()), oldTime, oldTime); err != nil {
				t.Fatal(err)
			}
		}
	}

	removed, err := store.PurgeTrash(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 {
		t.Fatalf("应只删除 1 个过期条目, got %d (%v)", len(removed), removed)
	}
	items, _ := store.ListTrash()
	if len(items) != 1 {
		t.Fatalf("未过期条目应保留, got %d 项", len(items))
	}
}

func TestPurgeTrashMissingDir(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "never-created"))
	removed, err := store.PurgeTrash(0)
	if err != nil {
		t.Fatalf("回收站不存在时不应报错: %v", err)
	}
	if len(removed) != 0 {
		t.Fatalf("应返回空列表, got %d", len(removed))
	}
}
