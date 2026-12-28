package storage

import (
	"testing"

	"kitsune.com.br/terminal/internal/session"
)

func TestStoreTabsAndBlocksPersistence(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open memory store: %v", err)
	}
	defer func() { _ = store.Close() }()

	tab := session.Tab{
		ID:        "tab-1",
		Title:     "Main",
		Position:  0,
		CWD:       "/Users/test",
		Shell:     "/bin/zsh",
		IsActive:  true,
		CreatedAt: 1000,
	}
	if err := store.UpsertTab(tab); err != nil {
		t.Fatalf("upsert tab: %v", err)
	}

	exit0 := 0
	fin := int64(1250)
	block := session.Block{
		ID:          "blk-1",
		TabID:       "tab-1",
		Seq:         1,
		Command:     "ls -la",
		CWD:         "/Users/test",
		Output:      "file.txt\n",
		ExitCode:    &exit0,
		Status:      session.BlockStatusFinished,
		StartedAt:   1000,
		FinishedAt:  &fin,
		DurationMs:  250,
		IsCollapsed: false,
	}
	if err := store.UpsertBlock(block); err != nil {
		t.Fatalf("upsert block: %v", err)
	}

	if err := store.SetBlockCollapsed("blk-1", true); err != nil {
		t.Fatalf("set collapsed: %v", err)
	}

	tabs, err := store.LoadTabs()
	if err != nil {
		t.Fatalf("load tabs: %v", err)
	}
	if len(tabs) != 1 {
		t.Fatalf("expected 1 tab, got %d", len(tabs))
	}
	if len(tabs[0].Blocks) != 1 {
		t.Fatalf("expected 1 block, got %d", len(tabs[0].Blocks))
	}
	got := tabs[0].Blocks[0]
	if got.Command != "ls -la" || !got.IsCollapsed || got.ExitCode == nil || *got.ExitCode != 0 {
		t.Fatalf("unexpected loaded block: %+v", got)
	}

	if err := store.DeleteTab("tab-1"); err != nil {
		t.Fatalf("delete tab: %v", err)
	}
	tabs, err = store.LoadTabs()
	if err != nil {
		t.Fatalf("reload tabs: %v", err)
	}
	if len(tabs) != 0 {
		t.Fatalf("expected 0 tabs after delete, got %d", len(tabs))
	}
}
