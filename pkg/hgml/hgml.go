/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package hgml is a Go binding for the T-Head SAIL management library
// libhgml.so. It dlopens libhgml.so directly, bypassing the removed HGGC NVML
// shim (libnvidia-ml.so). libhgml.so depends on libuki.so, which is loaded
// alongside it. The API mirrors NVML (symbol prefix hgml) and reuses NVML
// return-code semantics.
//
// Symbols are resolved at runtime via dlopen + dlsym, and the native library is
// not linked at compile time (like go-nvml), so the package builds and vets even
// without PPU hardware or libraries. Only the minimal function surface needed
// for device discovery is exposed.
//
// Concurrency: this package is NOT goroutine-safe. The dlopen handle and the
// resolved function pointers are process-global C variables, and LibraryName /
// loadErr are unsynchronized Go globals. Init, Shutdown and every device call
// must be serialized by the caller. The production contract is single-goroutine
// use: device discovery runs once at process startup (utils.BuildPPUDeviceInfo
// on the main goroutine, before any plugin goroutines start), and tests call
// these functions sequentially. sync.Once is deliberately NOT used for load():
// the failure path resets all state so a later Init can retry once the library
// becomes available, and Once would freeze the first (possibly failed) result.
//
// ABI scope: this is a minimal in-repo binding for device discovery only. The
// sibling project github.com/flytiger-eco/go-hgml maintains the fuller ABI
// layer for libhgml. Symbol names, return-code semantics and buffer sizes here
// are a hand-maintained subset and can drift from that layer and from newer
// libhgml releases; keep them in sync when the SDK ABI changes.
package hgml

/*
#cgo LDFLAGS: -ldl
#include <dlfcn.h>
#include <stdlib.h>

typedef int hgmlReturn_t;
typedef struct hgmlDevice_st* hgmlDevice_t;

typedef hgmlReturn_t (*fn_init_v2)(void);
typedef hgmlReturn_t (*fn_shutdown)(void);
typedef hgmlReturn_t (*fn_get_count_v2)(unsigned int*);
typedef hgmlReturn_t (*fn_get_handle_by_index_v2)(unsigned int, hgmlDevice_t*);
typedef hgmlReturn_t (*fn_get_index)(hgmlDevice_t, unsigned int*);
typedef hgmlReturn_t (*fn_get_uuid)(hgmlDevice_t, char*, unsigned int);
typedef hgmlReturn_t (*fn_get_name)(hgmlDevice_t, char*, unsigned int);
typedef hgmlReturn_t (*fn_get_max_mig_count)(hgmlDevice_t, unsigned int*);
typedef hgmlReturn_t (*fn_get_mig_handle_by_index)(hgmlDevice_t, unsigned int, hgmlDevice_t*);
typedef hgmlReturn_t (*fn_get_gpu_instance_id)(hgmlDevice_t, unsigned int*);
typedef hgmlReturn_t (*fn_get_compute_instance_id)(hgmlDevice_t, unsigned int*);
typedef const char* (*fn_error_string)(hgmlReturn_t);

static void* hgml_lib = NULL;
static fn_init_v2 p_init;
static fn_shutdown p_shutdown;
static fn_get_count_v2 p_get_count;
static fn_get_handle_by_index_v2 p_get_handle;
static fn_get_index p_get_index;
static fn_get_uuid p_get_uuid;
static fn_get_name p_get_name;
static fn_get_max_mig_count p_max_mig;
static fn_get_mig_handle_by_index p_mig_handle;
static fn_get_gpu_instance_id p_gpu_inst;
static fn_get_compute_instance_id p_compute_inst;
static fn_error_string p_error_string;

static int hgml_load(const char* path) {
	if (hgml_lib != NULL) {
		return 1;
	}
	hgml_lib = dlopen(path, RTLD_NOW | RTLD_GLOBAL);
	if (hgml_lib == NULL) {
		return 0;
	}
	p_init = (fn_init_v2)dlsym(hgml_lib, "hgmlInit_v2");
	p_shutdown = (fn_shutdown)dlsym(hgml_lib, "hgmlShutdown");
	p_get_count = (fn_get_count_v2)dlsym(hgml_lib, "hgmlDeviceGetCount_v2");
	p_get_handle = (fn_get_handle_by_index_v2)dlsym(hgml_lib, "hgmlDeviceGetHandleByIndex_v2");
	p_get_index = (fn_get_index)dlsym(hgml_lib, "hgmlDeviceGetIndex");
	p_get_uuid = (fn_get_uuid)dlsym(hgml_lib, "hgmlDeviceGetUUID");
	p_get_name = (fn_get_name)dlsym(hgml_lib, "hgmlDeviceGetName");
	p_max_mig = (fn_get_max_mig_count)dlsym(hgml_lib, "hgmlDeviceGetMaxMigDeviceCount");
	p_mig_handle = (fn_get_mig_handle_by_index)dlsym(hgml_lib, "hgmlDeviceGetMigDeviceHandleByIndex");
	p_gpu_inst = (fn_get_gpu_instance_id)dlsym(hgml_lib, "hgmlDeviceGetGpuInstanceId");
	p_compute_inst = (fn_get_compute_instance_id)dlsym(hgml_lib, "hgmlDeviceGetComputeInstanceId");
	p_error_string = (fn_error_string)dlsym(hgml_lib, "hgmlErrorString");
	if (!p_init || !p_shutdown || !p_get_count || !p_get_handle || !p_get_index ||
	    !p_get_uuid || !p_get_name || !p_max_mig || !p_mig_handle || !p_gpu_inst ||
	    !p_compute_inst || !p_error_string) {
		// Some symbols are missing: fail hard and clean up so a leftover hgml_lib
		// cannot make the next load short-circuit to a false success. After the
		// reset, retry semantics stay consistent.
		dlclose(hgml_lib);
		hgml_lib = NULL;
		// dlclose has unmapped the code pages, so all function pointers must be
		// reset together; otherwise the null-guards see dangling non-null pointers
		// and call unmapped memory, causing SIGSEGV.
		p_init = NULL; p_shutdown = NULL; p_get_count = NULL; p_get_handle = NULL;
		p_get_index = NULL; p_get_uuid = NULL; p_get_name = NULL; p_max_mig = NULL;
		p_mig_handle = NULL; p_gpu_inst = NULL; p_compute_inst = NULL; p_error_string = NULL;
		return 0;
	}
	return 1;
}

static const char* hgml_dlerror(void) { return dlerror(); }
static int hgml_loaded(void) { return hgml_lib != NULL; }

static hgmlReturn_t hgml_init(void) { return p_init ? p_init() : 1; }
static hgmlReturn_t hgml_shutdown(void) { return p_shutdown ? p_shutdown() : 1; }
static hgmlReturn_t hgml_get_count(unsigned int* c) { return p_get_count ? p_get_count(c) : 1; }
static hgmlReturn_t hgml_get_handle(unsigned int i, hgmlDevice_t* d) { return p_get_handle ? p_get_handle(i, d) : 1; }
static hgmlReturn_t hgml_get_index(hgmlDevice_t d, unsigned int* i) { return p_get_index ? p_get_index(d, i) : 1; }
static hgmlReturn_t hgml_get_uuid(hgmlDevice_t d, char* b, unsigned int n) { return p_get_uuid ? p_get_uuid(d, b, n) : 1; }
static hgmlReturn_t hgml_get_name(hgmlDevice_t d, char* b, unsigned int n) { return p_get_name ? p_get_name(d, b, n) : 1; }
static hgmlReturn_t hgml_max_mig(hgmlDevice_t d, unsigned int* c) { return p_max_mig ? p_max_mig(d, c) : 1; }
static hgmlReturn_t hgml_mig_handle(hgmlDevice_t d, unsigned int i, hgmlDevice_t* m) { return p_mig_handle ? p_mig_handle(d, i, m) : 1; }
static hgmlReturn_t hgml_gpu_inst(hgmlDevice_t d, unsigned int* i) { return p_gpu_inst ? p_gpu_inst(d, i) : 1; }
static hgmlReturn_t hgml_compute_inst(hgmlDevice_t d, unsigned int* i) { return p_compute_inst ? p_compute_inst(d, i) : 1; }
static const char* hgml_error_string(hgmlReturn_t r) { return p_error_string ? p_error_string(r) : "hgml not loaded"; }
*/
import "C"

import (
	"fmt"
	"unsafe"
)

// Return is an hgml call return code (int32, reusing NVML semantics).
type Return int32

const (
	// Success indicates the operation completed successfully.
	Success Return = 0
	// ErrorUninitialized indicates the management library was not initialized.
	ErrorUninitialized Return = 1
	// ErrorInvalidArgument indicates an invalid argument was supplied.
	ErrorInvalidArgument Return = 2
	// ErrorNotSupported indicates the operation is not supported.
	ErrorNotSupported Return = 3
	// ErrorNotFound indicates the requested device or MIG instance was not found.
	ErrorNotFound Return = 6
	// ErrorUnknown indicates an unknown error; Init also returns it when
	// libhgml.so cannot be loaded.
	ErrorUnknown Return = 999
)

// Buffer sizes (matching NVML v2: UUID_V2=96, NAME_V2=96). The shipped libhgml
// caps UUID at 64 bytes internally; 96 leaves ample headroom and aligns with
// the go-nvml baseline.
const (
	uuidBufferSize = 96
	nameBufferSize = 96
)

// LibraryName is the dlopen target library; it can be overridden in tests or
// special deployments.
var LibraryName = "libhgml.so"

// Device is a PPU device handle (a whole card or a MIG instance).
type Device struct {
	handle C.hgmlDevice_t
}

var loadErr string

// load resolves the library handle and symbol table into process-global C
// state. It must run under the single-goroutine contract described in the
// package doc; on failure it resets state so a subsequent Init can retry.
func load() error {
	if C.hgml_loaded() != 0 {
		return nil
	}
	cpath := C.CString(LibraryName)
	defer C.free(unsafe.Pointer(cpath))
	if C.hgml_load(cpath) == 0 {
		loadErr = fmt.Sprintf("failed to load %s: %s", LibraryName, C.GoString(C.hgml_dlerror()))
		return fmt.Errorf("%s", loadErr)
	}
	loadErr = ""
	return nil
}

// Init loads libhgml.so and initializes the management library.
func Init() Return {
	if err := load(); err != nil {
		return ErrorUnknown
	}
	return Return(C.hgml_init())
}

// Shutdown closes the management library (a no-op when not loaded).
func Shutdown() Return {
	if C.hgml_loaded() == 0 {
		return Success
	}
	return Return(C.hgml_shutdown())
}

// DeviceGetCount returns the number of whole-card devices.
func DeviceGetCount() (int, Return) {
	var count C.uint
	ret := Return(C.hgml_get_count(&count))
	return int(count), ret
}

// DeviceGetHandleByIndex returns a whole-card device handle by index.
func DeviceGetHandleByIndex(index int) (Device, Return) {
	var h C.hgmlDevice_t
	ret := Return(C.hgml_get_handle(C.uint(index), &h)) //nolint:gocritic // cgo false positive
	return Device{handle: h}, ret
}

// GetIndex returns the device index.
func (d Device) GetIndex() (int, Return) {
	var idx C.uint
	ret := Return(C.hgml_get_index(d.handle, &idx))
	return int(idx), ret
}

// GetUUID returns the device UUID.
func (d Device) GetUUID() (string, Return) {
	buf := make([]C.char, uuidBufferSize)
	ret := Return(C.hgml_get_uuid(d.handle, &buf[0], C.uint(len(buf))))
	return C.GoString(&buf[0]), ret
}

// GetName returns the device name (a MIG instance name looks like "MIG 1u.1g1gb").
func (d Device) GetName() (string, Return) {
	buf := make([]C.char, nameBufferSize)
	ret := Return(C.hgml_get_name(d.handle, &buf[0], C.uint(len(buf))))
	return C.GoString(&buf[0]), ret
}

// GetMaxMigDeviceCount returns the maximum number of MIG instances the device supports.
func (d Device) GetMaxMigDeviceCount() (int, Return) {
	var count C.uint
	ret := Return(C.hgml_max_mig(d.handle, &count))
	return int(count), ret
}

// GetMigDeviceHandleByIndex returns a MIG instance handle by index.
func (d Device) GetMigDeviceHandleByIndex(index int) (Device, Return) {
	var h C.hgmlDevice_t
	ret := Return(C.hgml_mig_handle(d.handle, C.uint(index), &h)) //nolint:gocritic // cgo false positive
	return Device{handle: h}, ret
}

// GetGpuInstanceID returns the MIG instance's GPU Instance ID.
func (d Device) GetGpuInstanceID() (int, Return) {
	var id C.uint
	ret := Return(C.hgml_gpu_inst(d.handle, &id))
	return int(id), ret
}

// GetComputeInstanceID returns the MIG instance's Compute Instance ID.
func (d Device) GetComputeInstanceID() (int, Return) {
	var id C.uint
	ret := Return(C.hgml_compute_inst(d.handle, &id))
	return int(id), ret
}

// ErrorString returns the description for a return code.
func ErrorString(r Return) string {
	return C.GoString(C.hgml_error_string(C.hgmlReturn_t(r)))
}

// LoadError returns the description of the most recent dlopen failure (for diagnostics).
func LoadError() string {
	return loadErr
}
