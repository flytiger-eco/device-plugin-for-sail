/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package handler

import (
	"sync"
	"testing"
	"time"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/types"
)

// TestHandlerSendPluginSignalDelivers verifies the normal (pre-Close) path:
// a signal sent through SendPluginSignal reaches the receiver.
func TestHandlerSendPluginSignalDelivers(t *testing.T) {
	h, err := NewHandler()
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	defer h.Close()

	want := types.PluginSignal{Name: "ppu", Action: types.PluginRestart}
	go h.SendPluginSignal(want)
	select {
	case got := <-h.GetSignals().PluginSignal:
		if got != want {
			t.Fatalf("got signal %+v, want %+v", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("signal not delivered")
	}
}

// TestHandlerGetSignalsCloseRace is a CR-4 regression test: GetSignals (like
// SendPluginSignal) read h.signals without synchronization while Close()
// nil-ed it under h.lock. The recover in SendPluginSignal only masked
// send-on-closed panics, not the field race. Run under -race.
//
// GetSignals is used as the concurrent field-read probe because it reads the
// same h.signals field without touching the channel: the go1.25-go1.27 race
// detector reports a false positive for close(ch) concurrent with a send on
// ch (chansend's pre-lock racereadpc vs closechan's racewritepc), so a live
// SendPluginSignal cannot be stressed against Close under -race. The send
// path itself is covered by TestHandlerSendPluginSignalDelivers and
// TestHandlerSendPluginSignalShutdown.
func TestHandlerGetSignalsCloseRace(t *testing.T) {
	h, err := NewHandler()
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if s := h.GetSignals(); s == nil {
					t.Error("GetSignals returned nil after Close")
					return
				}
			}
		}()
	}

	h.Close()
	close(stop)
	wg.Wait()

	// Close must stay idempotent.
	h.Close()
}

// TestHandlerSendPluginSignalShutdown exercises the send path around shutdown:
// concurrent senders drain cleanly, Close is idempotent, and a post-Close send
// is dropped without panicking. Senders are waited on before Close so every
// send happens-before the close (avoiding the detector's close-vs-send false
// positive); the post-Close send runs on the test goroutine, also ordered.
func TestHandlerSendPluginSignalShutdown(t *testing.T) {
	h, err := NewHandler()
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	var senders, receiver sync.WaitGroup
	receiver.Add(1)
	go func() {
		defer receiver.Done()
		for range h.GetSignals().PluginSignal {
		}
	}()
	for i := 0; i < 4; i++ {
		senders.Add(1)
		go func() {
			defer senders.Done()
			for j := 0; j < 200; j++ {
				h.SendPluginSignal(types.PluginSignal{Name: "ppu", Action: types.PluginRestart})
			}
		}()
	}
	// Wait for every send to be drained before Close so each send
	// happens-before the close.
	senders.Wait()
	h.Close()
	receiver.Wait()

	h.Close()
	// Post-Close send must be dropped, not panic.
	h.SendPluginSignal(types.PluginSignal{Name: "ppu", Action: types.PluginStop})
}
