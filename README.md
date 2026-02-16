# go-bof

bof/coff loader for windows x64 written in go. loads and executes beacon object files in-process with no cgo and no `syscall` package dependency for the hot path. the entire execution pipeline including the outbound windows api calls, bof entry invocation, and beacon api callbacks from native code back into go runs through a custom abi bridge implemented in plan 9 assembly, you can find that in [go-wincall](https://github.com/carved4/go-wincall)

## architecture

```
bof native code (x64)
  │
  ├─ outbound calls ──→ wincall_asmstdcall ──→ windows api
  │                      (go → win x64)
  │
  └─ beacon callbacks ─→ callbackasm_common ──→ callbackWrap ──→ go handler
                          (win x64 → go)
```

### coff loader (`pkg/coff/coff.go`)

parses the coff header, section headers, symbol table, and string table from raw `.o` bytes. allocates memory for each section via `NtAllocateVirtualMemory` (indirect syscall), copies raw section data, then processes relocations:

- `IMAGE_REL_AMD64_ADDR64`  absolute 64-bit patch
- `IMAGE_REL_AMD64_ADDR32NB` 32-bit rva relative to section base
- `IMAGE_REL_AMD64_REL32` through `REL32_5` rip-relative with variable addend

external symbols prefixed `__imp_` are resolved through a manually constructed got (global offset table) an rw allocation where each slot holds a resolved function pointer, and the relocation points to the slot. bss symbols get their own rw region. after relocations, executable sections are flipped to `PAGE_EXECUTE_READ` via `NtProtectVirtualMemory`. the entry point (default symbol name `go`) is located in the symbol table and invoked via `wc.CallG0`.

cleanup is deferred bc all section allocations, got, and bss are freed via `NtFreeVirtualMemory` after the bof returns.

### abi bridge (`go-wincall`)

the core problem: go uses a register-based internal abi while windows x64 uses its own register convention (rcx/rdx/r8/r9 + shadow space). assembly code defaults to abi0 (stack-based) when calling go functions, with the linker inserting abi0→abiinternal wrappers. this means:

1. **go → windows** (`wincall_asmstdcall`): takes a `libcall` struct pointer (fn, argc, args ptr), aligns the stack to 16 bytes, dispatches up to 16 args into rcx/rdx/r8/r9 + stack slots per win x64 convention, then `CALL`s the target. runs on g0 via `runtime.systemstack`.

2. **windows → go** (`callbackasm_common`): 48 pre-allocated trampoline entry points (`callbackasm0` through `callbackasm47`), each setting a slot index in rax and jumping to the common handler. the common handler:
   - is `NOSPLIT|NOFRAME` the go assembler's automatic bp save (which adds 8 bytes to any declared frame) is suppressed to keep sp-relative offsets exact
   - pushes all 8 windows callee-saved integer registers (rbx, rbp, rdi, rsi, r12-r15) since the go `CALL` may clobber them
   - spills rcx/rdx/r8/r9 to the caller's shadow space, making args 0-3 contiguous with stack args 4+
   - builds a `callbackArgs` struct (index, args pointer, result) on the stack
   - places a pointer to the struct at `0(SP)` — the correct abi0 argument position — before `CALL ·callbackWrap(SB)`
   - the linker-generated abi0→abiinternal wrapper reads this pointer from the stack and passes it in rax to the actual go function

### beacon api (`pkg/coff/beacon_api.go`)

48 callback slots registered via `wc.NewCallback`, each wrapping a typed go handler. the wrappers extract arguments from the raw spilled-args pointer using `wc.CallbackArg(args, n)` which reads `*(uintptr)(args + n*8)`. implemented apis:

- **output**: `BeaconOutput`, `BeaconPrintf` (with full printf format parsing including `%s`, `%ls`, `%S`, `%d`, `%x`, `%p`, width specifiers)
- **data parsing**: `BeaconDataParse`, `BeaconDataInt`, `BeaconDataShort`, `BeaconDataLength`, `BeaconDataExtract`, `BeaconDataLong`, `BeaconDataPtr`
- **format buffers**: `BeaconFormatAlloc`, `BeaconFormatReset`, `BeaconFormatFree`, `BeaconFormatAppend`, `BeaconFormatPrintf`, `BeaconFormatToString`, `BeaconFormatInt`
- **token**: `BeaconUseToken`, `BeaconRevertToken`, `BeaconIsAdmin`
- **process**: `BeaconGetSpawnTo`, `BeaconSpawnTemporaryProcess`, `BeaconInjectProcess`, `BeaconInjectTemporaryProcess`, `BeaconCleanupProcess`
- **memory**: `BeaconVirtualAlloc`, `BeaconVirtualProtect`, `BeaconVirtualFree`, `BeaconVirtualQuery`, `BeaconUnmapViewOfFile`
- **handles**: `BeaconOpenProcess`, `BeaconCloseHandle`, `BeaconDuplicateHandle`, `BeaconOpenThread`
- **threads**: `BeaconGetThreadContext`, `BeaconSetThreadContext`, `BeaconResumeThread`
- **memory io**: `BeaconReadProcessMemory`, `BeaconWriteProcessMemory`
- **misc**: `BeaconInformation`, `BeaconGetOutputData`, `BeaconAddValue`/`GetValue`/`RemoveValue`, `BeaconDownload`, `toWideChar`

### symbol resolution (`pkg/coff/coff.go` — `resolveImport`)

imports are resolved by splitting `dll$function` names, hashing with `wc.GetHash`, and walking the peb export tables via `go-wincall/pkg/resolve`. searches kernel32, ntdll, and kernelbase first (always loaded), then a set of optional dlls (advapi32, ws2_32, ole32, etc.) first by peb walk, then by `LdrLoadDll` if not already mapped. beacon api symbols are matched by name and return the corresponding callback trampoline address. c++ runtime symbols (mingw `_Znwy`, `_ZdlPv`, vtable/typeinfo prefixes, exception handling) are mapped to msvcrt/ucrtbase equivalents.

### arg packing (`pkg/coff/coff_args.go`)

bof arguments are serialized into a length-prefixed binary buffer compatible with the `BeaconDataParse` api. supported type prefixes:

| prefix | type | encoding |
|--------|------|----------|
| `z` | string | 4-byte le length + null-terminated utf8 |
| `Z` | wide string | 4-byte le length + null-terminated utf16le |
| `i` | int32 | 4-byte le |
| `s` | int16 | 2-byte le |
| `b` | binary | 4-byte le length + raw hex-decoded bytes |

the packed buffer is prepended with a 4-byte total length, matching the format `BeaconDataParse` expects (it skips the first 4 bytes and uses the rest as the data stream).

## usage

```go
bofBytes, _ := os.ReadFile("whoami.x64.o")
output, err := coff.LoadBOF(bofBytes, nil)
```

with arguments:

```go
args, _ := coff.PackArgs([]string{"zgoogle.com", "z8.8.8.8", "s1"})
output, err := coff.LoadBOF(bofBytes, args)
```

custom entry point (default is `go`):

```go
output, err := coff.LoadBOFWithEntry(bofBytes, args, "myentry")
```

## dependencies

- [go-wincall](https://github.com/carved4/go-wincall) — plan 9 asm windows api bridge, peb walking, indirect syscalls, callback trampolines
- go 1.24+ 
- windows x64 only

