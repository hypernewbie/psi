package mcp

import (
	"bytes"
	"math/rand"
	"strconv"
	"testing"
)

func ringTestBytes(seed, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(seed*37 + i*17 + (i>>8)*29)
	}
	return out
}

func ringFirstMismatch(got, want []byte) int {
	n := min(len(got), len(want))
	for i := 0; i < n; i++ {
		if got[i] != want[i] {
			return i
		}
	}
	if len(got) != len(want) {
		return n
	}
	return -1
}

func checkRingString(t *testing.T, label, got, want string) {
	t.Helper()
	if got == want {
		return
	}
	t.Fatalf("%s: len=%d want=%d first mismatch offset=%d", label, len(got), len(want), ringFirstMismatch([]byte(got), []byte(want)))
}

func runRingCase(t *testing.T, limit int, inputs ...[]byte) {
	t.Helper()
	ring := ringBuffer{limit: limit}
	var history []byte
	type snapshot struct{ got, want string }
	var snapshots []snapshot
	retain := max(0, limit)
	for i, input := range inputs {
		label := "write-" + strconv.Itoa(i)
		// Keep the entire history so the oracle never has to simulate a ring.
		history = append(history, input...)
		original := history[len(history)-len(input):]
		want := string(history[max(0, len(history)-retain):])
		n, err := ring.Write(input)
		if err != nil || n != len(input) {
			t.Fatalf("%s: Write returned n=%d err=%v; want n=%d nil", label, n, err, len(input))
		}
		if !bytes.Equal(input, original) {
			t.Fatalf("%s: input changed at offset %d (len=%d)", label, ringFirstMismatch(input, original), len(input))
		}
		clear(input) // Write must not retain the caller's bytes.
		snapshots = append(snapshots, snapshot{ring.String(), want})
		for j, saved := range snapshots {
			checkRingString(t, label+"/snapshot-"+strconv.Itoa(j), saved.got, saved.want)
		}
	}
}

func TestStderrRingTail(t *testing.T) {
	for _, tc := range []struct {
		limit int
		sizes []int
	}{
		{-1, []int{1, 9, maxStderrRetain + 1}},
		{0, []int{1, 9, maxStderrRetain + 1}},
		{1, []int{1, 1, 5, 2, 1}},
		// Wrap again after the exact replacement so the larger write also
		// has to discard a nonzero oldest-byte offset.
		{7, []int{3, 2, 5, 7, 1, 9, 1, 4}},
		{maxStderrRetain, []int{40_000, 30_000, maxStderrRetain, maxStderrRetain + 4_321, 1, 128, 32_767}},
	} {
		t.Run("limit/"+strconv.Itoa(tc.limit), func(t *testing.T) {
			inputs := [][]byte{nil}
			for i, size := range tc.sizes {
				inputs = append(inputs, ringTestBytes(i+1, size))
			}
			runRingCase(t, tc.limit, append(inputs, nil)...)
		})
	}
	t.Run("split-wrap", func(t *testing.T) {
		const chunk = 32_767
		fill := ringTestBytes(1, maxStderrRetain)
		first := ringTestBytes(2, chunk)
		second := ringTestBytes(3, chunk)
		third := ringTestBytes(4, chunk)
		// The third chunk places NUL and invalid UTF-8 across the physical end.
		third[1], third[2] = 0x00, 0xff
		runRingCase(t, maxStderrRetain, fill, first, second, third)
	})
}

func TestStderrRingWritePartitions(t *testing.T) {
	// Small limits force repeated wraps, including non-power-of-two lengths.
	for limit := 1; limit <= 16; limit++ {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			rng := rand.New(rand.NewSource(int64(limit)))
			for range 8 {
				inputs := make([][]byte, 24)
				for i := range inputs {
					inputs[i] = make([]byte, rng.Intn(limit+2))
					rng.Read(inputs[i])
				}
				runRingCase(t, limit, inputs...)
			}
		})
	}
}

func TestStderrRingWipesReplacedStorage(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"growth", "def", "abcdef"},
		{"replacement", "12345678", "2345678"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Include a nonzero byte beyond the live slice to check that the
			// whole retired allocation is cleared, not just the old length.
			old := []byte("abc!")
			ring := ringBuffer{data: old[:3:4], limit: 7}
			if _, err := ring.Write([]byte(tc.input)); err != nil {
				t.Fatal(err)
			}
			checkRingString(t, tc.name, ring.String(), tc.want)
			for i, b := range old {
				if b != 0 {
					t.Fatalf("retired byte %d survived replacement", i)
				}
			}
		})
	}
}

var (
	stderrRingBenchString string
	stderrRingBenchLen    int
)

func BenchmarkStderrRing(b *testing.B) {
	const limit = maxStderrRetain
	prefill := ringTestBytes(60, limit)
	extra := ringTestBytes(61, 1)
	twoChunks := ringTestBytes(62, 2*32_768)
	writes := []struct {
		name string
		data []byte
	}{
		{"write/1", ringTestBytes(63, 1)},
		{"write/128", ringTestBytes(64, 128)},
		{"write/32767", ringTestBytes(65, 32_767)},
		{"write/32768", ringTestBytes(66, 32_768)},
	}

	b.Run("growth", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			r := ringBuffer{limit: limit}
			_, _ = r.Write(twoChunks[:32_768])
			_, _ = r.Write(twoChunks[32_768:])
			stderrRingBenchLen = len(r.data)
		}
	})

	// Prefill, then wrap once so String must read two spans.
	b.Run("string", func(b *testing.B) {
		b.ReportAllocs()
		r := ringBuffer{limit: limit}
		_, _ = r.Write(prefill)
		_, _ = r.Write(extra)
		for b.Loop() {
			stderrRingBenchString = r.String()
		}
	})

	for _, tc := range writes {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			r := ringBuffer{limit: limit}
			_, _ = r.Write(prefill)
			for b.Loop() {
				_, _ = r.Write(tc.data)
			}
			stderrRingBenchLen = len(r.data)
		})
	}
}
