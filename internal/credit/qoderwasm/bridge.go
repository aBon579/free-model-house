package qoderwasm

import (
	"context"
	"errors"
	"strings"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// wasmBridge implements just the pinned module's wasm-bindgen ABI. Temporary
// arguments live only in this request's runtime; returned strings and Rust
// objects are explicitly released, and closing the runtime reclaims all memory.
type wasmBridge struct {
	ctx  context.Context
	mod  api.Module
	heap *objectHeap
}

func newWASMBridge(ctx context.Context) (*wasmBridge, func(), error) {
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().
		WithCompilationCache(compilationCache).
		WithMemoryLimitPages(4096).
		WithCloseOnContextDone(true))
	closed := false
	closeRuntime := func() {
		if !closed {
			closed = true
			_ = rt.Close(context.Background())
		}
	}
	compiled, err := rt.CompileModule(ctx, officialWASM)
	if err != nil {
		closeRuntime()
		return nil, func() {}, errors.New("qoderwasm: compile official module failed")
	}
	heap := newObjectHeap()
	if err = heap.instantiate(ctx, rt, compiled); err != nil {
		closeRuntime()
		return nil, func() {}, errors.New("qoderwasm: instantiate host imports failed")
	}
	mod, err := rt.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithStartFunctions())
	if err != nil {
		closeRuntime()
		return nil, func() {}, errors.New("qoderwasm: instantiate official module failed")
	}
	return &wasmBridge{ctx: ctx, mod: mod, heap: heap}, closeRuntime, nil
}

func (b *wasmBridge) call(name string, args ...uint64) ([]uint64, error) {
	if err := b.ctx.Err(); err != nil {
		return nil, err
	}
	fn := b.mod.ExportedFunction(name)
	if fn == nil {
		return nil, errors.New("qoderwasm: missing WASM export " + name)
	}
	result, err := fn.Call(b.ctx, args...)
	if err != nil {
		// WASM errors can contain input-derived text. Never expose that text.
		return nil, errors.New("qoderwasm: WASM call failed: " + name)
	}
	return result, nil
}

func (b *wasmBridge) release(name string, args ...uint64) {
	// Cancellation closes the module; runtime.Close remains the final cleanup.
	if !b.mod.IsClosed() {
		_, _ = b.call(name, args...)
	}
}

func (b *wasmBridge) input(s string) ([]uint64, error) {
	r, err := b.call("__wbindgen_export2", uint64(len(s)), 1)
	if err != nil {
		return nil, err
	}
	ptr := uint32(r[0])
	if !b.mod.Memory().WriteString(ptr, s) {
		return nil, errors.New("qoderwasm: input memory out of bounds")
	}
	return []uint64{uint64(ptr), uint64(len(s))}, nil
}

func (b *wasmBridge) invokeFrame(name string, prefix []uint64, inputs []string) (uint32, func(), error) {
	pairs := make([][2]uint64, 0, len(inputs)+2)
	for _, input := range inputs {
		pair, err := b.input(input)
		if err != nil {
			return 0, func() {}, err
		}
		pairs = append(pairs, [2]uint64{uint64(pair[0]), uint64(pair[1])})
	}
	return b.invokeFramePairs(name, prefix, pairs)
}

func (b *wasmBridge) invokeFramePairs(name string, prefix []uint64, pairs [][2]uint64) (uint32, func(), error) {
	r, err := b.call("__wbindgen_add_to_stack_pointer", uint64(uint32(0xfffffff0)))
	if err != nil {
		return 0, func() {}, err
	}
	sp := uint32(r[0])
	cleanup := func() { b.release("__wbindgen_add_to_stack_pointer", 16) }
	args := append([]uint64{uint64(sp)}, prefix...)
	for _, pair := range pairs {
		args = append(args, pair[0], pair[1])
	}
	_, err = b.call(name, args...)
	return sp, cleanup, err
}

func (b *wasmBridge) words(sp uint32, count int) ([]uint32, error) {
	out := make([]uint32, count)
	for i := range out {
		v, ok := b.mod.Memory().ReadUint32Le(sp + uint32(i*4))
		if !ok {
			return nil, errors.New("qoderwasm: result memory out of bounds")
		}
		out[i] = v
	}
	return out, nil
}

func (b *wasmBridge) stringResult(name string, prefix []uint64, inputs []string, fallible bool) (string, error) {
	sp, cleanup, err := b.invokeFrame(name, prefix, inputs)
	defer cleanup()
	if err != nil {
		return "", err
	}
	count := 2
	if fallible {
		count = 4
	}
	words, err := b.words(sp, count)
	if err != nil {
		return "", err
	}
	if fallible && words[3] != 0 {
		b.heap.drop(words[2])
		return "", errors.New("qoderwasm: official module rejected " + name)
	}
	ptr, length := words[0], words[1]
	defer b.release("__wbindgen_export4", uint64(ptr), uint64(length), 1)
	buf, ok := b.mod.Memory().Read(ptr, length)
	if !ok {
		return "", errors.New("qoderwasm: string memory out of bounds")
	}
	return string(buf), nil
}

func (b *wasmBridge) pointerResult(name string, prefix []uint64, inputs []string) (uint32, error) {
	sp, cleanup, err := b.invokeFrame(name, prefix, inputs)
	defer cleanup()
	if err != nil {
		return 0, err
	}
	words, err := b.words(sp, 3)
	if err != nil {
		return 0, err
	}
	if words[2] != 0 {
		b.heap.drop(words[1])
		return 0, errors.New("qoderwasm: official module rejected " + name)
	}
	if words[0] == 0 {
		return 0, errors.New("qoderwasm: official module returned a null object")
	}
	return words[0], nil
}

func (b *wasmBridge) rawPointerResult(name string, prefix []uint64, pairs [][2]uint64) (uint32, error) {
	sp, cleanup, err := b.invokeFramePairs(name, prefix, pairs)
	defer cleanup()
	if err != nil {
		return 0, err
	}
	words, err := b.words(sp, 1)
	if err != nil {
		return 0, err
	}
	if words[0] == 0 {
		return 0, errors.New("qoderwasm: official module returned a null object")
	}
	return words[0], nil
}

func (b *wasmBridge) optionalStringResult(name string, prefix []uint64) (string, error) {
	sp, cleanup, err := b.invokeFrame(name, prefix, nil)
	defer cleanup()
	if err != nil {
		return "", err
	}
	words, err := b.words(sp, 2)
	if err != nil {
		return "", err
	}
	ptr, length := words[0], words[1]
	if ptr == 0 {
		return "", nil
	}
	defer b.release("__wbindgen_export4", uint64(ptr), uint64(length), 1)
	buf, ok := b.mod.Memory().Read(ptr, length)
	if !ok {
		return "", errors.New("qoderwasm: string memory out of bounds")
	}
	return string(buf), nil
}

func (b *wasmBridge) requestHeaders(resultPtr uint32) (map[string]string, error) {
	headerResult, err := b.call("requestresult_headers", uint64(resultPtr))
	if err != nil {
		return nil, err
	}
	headers, ok := b.heap.take(uint32(headerResult[0])).(map[string]string)
	if !ok {
		return nil, errors.New("qoderwasm: headers were not a Map")
	}
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		if !validHeaderName(k) || strings.ContainsAny(v, "\r\n\x00") {
			return nil, errors.New("qoderwasm: invalid request header")
		}
		out[k] = v
	}
	return out, nil
}
