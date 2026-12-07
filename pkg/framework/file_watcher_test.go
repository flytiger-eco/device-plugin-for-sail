/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package framework

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
)

// waitFileEvent waits for an event whose path equals want.
func waitFileEvent(t *testing.T, events <-chan FileEvent, want, msg string) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case e := <-events:
			if e.Path == want {
				return
			}
		case <-deadline:
			t.Fatalf("%s (no event for %q)", msg, want)
		}
	}
}

// TestFileWatcherManagerRestart is a CR-10 regression test: Stop used to close
// the shared stopChan, so a restarted manager reused a closed channel (its
// loops exited immediately and the second Stop panicked on double close).
func TestFileWatcherManagerRestart(t *testing.T) {
	fwm := NewFileWatcherManager(logr.Discard())
	dir := t.TempDir()
	events := make(chan FileEvent, 16)
	if err := fwm.Register(&FileWatcherConfig{
		WatchPath: dir,
		Callback:  func(e FileEvent) { events <- e },
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	if err := fwm.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	fwm.Stop()

	// Restart must deliver events again.
	if err := fwm.Start(); err != nil {
		t.Fatalf("Start after Stop: %v", err)
	}
	file := filepath.Join(dir, "after-restart.txt")
	if err := os.WriteFile(file, []byte("x"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	waitFileEvent(t, events, file, "no event delivered after Stop->Start")

	// Stopping twice (and after the deferred Stop) must be safe.
	fwm.Stop()
	fwm.Stop()
}

// TestFileWatcherManagerStopStartRace is a CR-4 regression test: watchLoop
// read fwm.watcher without synchronization while Stop() nil-ed it under the
// lock. Run under -race with concurrent event traffic and Stop/Start cycles.
func TestFileWatcherManagerStopStartRace(t *testing.T) {
	fwm := NewFileWatcherManager(logr.Discard())
	dir := t.TempDir()
	if err := fwm.Register(&FileWatcherConfig{
		WatchPath: dir,
		Callback:  func(FileEvent) {},
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := fwm.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Continuous event traffic keeps watchLoop reading the watcher field.
	traffic := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-traffic:
				return
			default:
			}
			_ = os.WriteFile(filepath.Join(dir, "traffic.txt"), []byte{byte(i)}, 0644)
		}
	}()

	for i := 0; i < 20; i++ {
		fwm.Stop()
		if err := fwm.Start(); err != nil {
			t.Fatalf("Start cycle %d: %v", i, err)
		}
	}
	close(traffic)
	wg.Wait()
	fwm.Stop()
}

// TestFileWatcherDirectFileWatch is a CR-10 regression test: WatchPath is
// documented as file-or-directory, but dispatchEvent only matched the parent
// directory, so a direct file watch never fired.
func TestFileWatcherDirectFileWatch(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "watched.sock")
	if err := os.WriteFile(file, []byte("init"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	fwm := NewFileWatcherManager(logr.Discard())
	events := make(chan FileEvent, 8)
	if err := fwm.Register(&FileWatcherConfig{
		WatchPath: file,
		Callback:  func(e FileEvent) { events <- e },
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := fwm.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer fwm.Stop()

	if err := os.WriteFile(file, []byte("updated"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	waitFileEvent(t, events, file, "direct file watch never fired")
}

// TestFileWatcherRegisterAfterStart is a CR-10 regression test: Register used
// to only append the config, so a watcher registered after Start never got an
// fsnotify watch.
func TestFileWatcherRegisterAfterStart(t *testing.T) {
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	fwm := NewFileWatcherManager(logr.Discard())
	if err := fwm.Register(&FileWatcherConfig{
		WatchPath: dir1,
		Callback:  func(FileEvent) {},
	}); err != nil {
		t.Fatalf("Register dir1: %v", err)
	}
	if err := fwm.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer fwm.Stop()

	events := make(chan FileEvent, 8)
	if err := fwm.Register(&FileWatcherConfig{
		WatchPath: dir2,
		Callback:  func(e FileEvent) { events <- e },
	}); err != nil {
		t.Fatalf("Register dir2 after Start: %v", err)
	}
	file := filepath.Join(dir2, "late.txt")
	if err := os.WriteFile(file, []byte("x"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	waitFileEvent(t, events, file, "Register after Start did not add a live watch")
}
