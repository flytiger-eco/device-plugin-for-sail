/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package hgml

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// These tests cover hardware-independent paths: return-code constants, load
// failure, Shutdown no-op when not loaded, null-guards when not loaded, and the
// partial-symbol stub path. No real libhgml is required.

func TestReturnCodeValues(t *testing.T) {
	cases := map[Return]int32{
		Success:              0,
		ErrorUninitialized:   1,
		ErrorInvalidArgument: 2,
		ErrorNotSupported:    3,
		ErrorNotFound:        6,
		ErrorUnknown:         999,
	}
	for r, want := range cases {
		if int32(r) != want {
			t.Errorf("return code %d want %d", int32(r), want)
		}
	}
}

func withMissingLib(t *testing.T) {
	t.Helper()
	old := LibraryName
	LibraryName = "/nonexistent/libhgml_missing_for_test.so"
	t.Cleanup(func() { LibraryName = old })
}

func TestInitMissingLibrary(t *testing.T) {
	withMissingLib(t)
	if ret := Init(); ret != ErrorUnknown {
		t.Fatalf("Init with missing lib want ErrorUnknown, got %v", ret)
	}
	if LoadError() == "" {
		t.Fatal("LoadError must be set after a failed load")
	}
}

func TestInitMissingLibraryRetryConsistent(t *testing.T) {
	withMissingLib(t)
	if ret := Init(); ret != ErrorUnknown {
		t.Fatalf("Init#1 want ErrorUnknown, got %v", ret)
	}
	if ret := Init(); ret != ErrorUnknown {
		t.Fatalf("Init#2 after failed load must still fail, got %v", ret)
	}
}

func TestShutdownNotLoaded(t *testing.T) {
	withMissingLib(t)
	_ = Init() // fails; hgml_lib stays NULL
	if ret := Shutdown(); ret != Success {
		t.Fatalf("Shutdown when not loaded want Success no-op, got %v", ret)
	}
}

func TestDeviceGetCountNotLoaded(t *testing.T) {
	withMissingLib(t)
	_ = Init()
	if _, ret := DeviceGetCount(); ret == Success {
		t.Fatal("DeviceGetCount without a loaded library must not succeed (null-guard)")
	}
}

// TestPartialSymbolFailureSafe uses a stub library with an incomplete export set
// to cover the "dlopen succeeds but some symbols are missing" path (which the
// missing-lib test cannot reach). It also locks in two guarantees: a retry must
// not report a false success, and after dlclose the function pointers are reset
// so device calls return safely via the null-guards instead of SIGSEGV. It fails
// against the pre-fix code.
func TestPartialSymbolFailureSafe(t *testing.T) {
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("cc unavailable")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "stub.c")
	// Export every required symbol except hgmlDeviceGetMaxMigDeviceCount -> triggers partial-symbol failure.
	code := "int hgmlInit_v2(void){return 0;}\n" +
		"int hgmlShutdown(void){return 0;}\n" +
		"int hgmlDeviceGetCount_v2(unsigned int*c){*c=8;return 0;}\n" +
		"int hgmlDeviceGetHandleByIndex_v2(unsigned int i,void**d){return 0;}\n" +
		"int hgmlDeviceGetIndex(void*d,unsigned int*i){*i=0;return 0;}\n" +
		"int hgmlDeviceGetUUID(void*d,char*b,unsigned int n){return 0;}\n" +
		"int hgmlDeviceGetName(void*d,char*b,unsigned int n){return 0;}\n" +
		"int hgmlDeviceGetGpuInstanceId(void*d,unsigned int*i){return 0;}\n" +
		"int hgmlDeviceGetComputeInstanceId(void*d,unsigned int*i){return 0;}\n" +
		"const char* hgmlErrorString(int r){return \"stub\";}\n"
	if err := os.WriteFile(src, []byte(code), 0644); err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(dir, "stub.so")
	args := []string{"-shared", "-fPIC", "-o", lib, src}
	if runtime.GOOS == "darwin" {
		args = []string{"-dynamiclib", "-o", lib, src}
	}
	if out, err := exec.Command(cc, args...).CombinedOutput(); err != nil {
		t.Skipf("stub compile failed: %v\n%s", err, out)
	}
	old := LibraryName
	LibraryName = lib
	t.Cleanup(func() { LibraryName = old })

	if ret := Init(); ret != ErrorUnknown {
		t.Fatalf("partial-symbol Init#1 want ErrorUnknown, got %v", ret)
	}
	// A retry after failure must not short-circuit to a false success.
	if ret := Init(); ret != ErrorUnknown {
		t.Fatalf("partial-symbol Init#2 retry must still fail, got %v", ret)
	}
	// After dlclose the pointers are reset; device calls must return safely via null-guards, not SIGSEGV.
	if _, ret := DeviceGetCount(); ret == Success {
		t.Fatal("DeviceGetCount after partial-fail must not succeed (null-guard, no SIGSEGV)")
	}
}
