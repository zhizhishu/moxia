// Local adapter for lm-detector SDK 0.3 @ 99c77bca, MIT (see data/README.md).
package fingerprint

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
)

//go:embed rerank.wasm
var wasmBytes []byte

var kernelSlot = make(chan struct{}, 1)

type compiledKernel struct {
	rt  wazero.Runtime
	mod wazero.CompiledModule
}

var loadCompiledKernel = sync.OnceValues(func() (*compiledKernel, error) {
	if fmt.Sprintf("%x", sha256.Sum256(wasmBytes)) != "de671313926e779dfd4e89fdb67428011b3bcaa88fadec5f4827bd708a507f4e" {
		return nil, errors.New("shortlist WASM hash mismatch")
	}
	cfg := wazero.NewRuntimeConfig().WithMemoryLimitPages(2048).WithCloseOnContextDone(true)
	rt := wazero.NewRuntimeWithConfig(context.Background(), cfg)
	mod, err := rt.CompileModule(context.Background(), wasmBytes)
	if err != nil {
		_ = rt.Close(context.Background())
		return nil, fmt.Errorf("compile shortlist: %w", err)
	}
	return &compiledKernel{rt: rt, mod: mod}, nil
})

func init() { adjustShortlist = wasmAdjust }

func wasmAdjust(parent context.Context, scores []float64, answers [][]int, refs [][]float64) error {
	if len(answers) != 3 || len(scores) == 0 || len(scores) != len(refs) {
		return errors.New("shortlist shape mismatch")
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	select {
	case kernelSlot <- struct{}{}:
		defer func() { <-kernelSlot }()
	case <-ctx.Done():
		return ctx.Err()
	}
	compiled, err := loadCompiledKernel()
	if err != nil {
		return err
	}
	top := make([]int, len(scores))
	for i := range top {
		top[i] = i
	}
	sort.SliceStable(top, func(i, j int) bool { return scores[top[i]] > scores[top[j]] })
	top = top[:min(len(top), 4)]
	words := []uint32{uint32(len(top))}
	for _, i := range top {
		for _, v := range refs[i] {
			words = append(words, uint32(v))
		}
	}
	for _, seq := range answers {
		if len(seq) < 80 || len(seq) > 1<<16 {
			return errors.New("invalid shortlist answer length")
		}
		words = append(words, uint32(len(seq)))
		for _, v := range seq {
			if v < 1 || v > 355 {
				return errors.New("invalid shortlist answer")
			}
			words = append(words, uint32(v))
		}
	}
	// Fresh isolated module per call from precompiled artifact; an interrupted call cannot poison the next request.
	mod, err := compiled.rt.InstantiateModule(ctx, compiled.mod, wazero.NewModuleConfig().WithName(""))
	if err != nil {
		return fmt.Errorf("instantiate shortlist: %w", err)
	}
	defer mod.Close(context.Background())
	alloc, adjust, mem := mod.ExportedFunction("allocate"), mod.ExportedFunction("adjust"), mod.Memory()
	if alloc == nil || adjust == nil || mem == nil {
		return errors.New("shortlist ABI mismatch")
	}
	addr, err := alloc.Call(ctx, uint64(len(words)))
	if err != nil || len(addr) != 1 {
		return fmt.Errorf("shortlist allocation failed: %w", err)
	}
	buf, ok := mem.Read(uint32(addr[0]), uint32(len(words)*4))
	if !ok {
		return errors.New("shortlist input outside memory")
	}
	for j, v := range words {
		binary.LittleEndian.PutUint32(buf[4*j:], v)
	}
	output, err := adjust.Call(ctx)
	if err != nil {
		return fmt.Errorf("shortlist kernel failed: %w", err)
	}
	if len(output) != 1 || output[0] == 0 {
		return errors.New("shortlist kernel failed")
	}
	out, ok := mem.Read(uint32(output[0]), uint32(len(top)*8))
	if !ok {
		return errors.New("shortlist output outside memory")
	}
	values := make([]float64, len(top))
	for j, i := range top {
		values[j] = scores[i] + math.Float64frombits(binary.LittleEndian.Uint64(out[8*j:]))
		if math.IsNaN(values[j]) || math.IsInf(values[j], 0) {
			return errors.New("non-finite shortlist output")
		}
	}
	for j, i := range top {
		scores[i] = values[j]
	}
	return nil
}
