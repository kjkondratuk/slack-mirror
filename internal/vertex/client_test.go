package vertex

import (
	"context"
	"testing"
)

// FakeClient satisfies the Client interface for consumers to test against.
func TestFakeClientRoundtrip(t *testing.T) {
	ctx := context.Background()
	fc := &FakeClient{
		EmbedFn: func(ctx context.Context, texts []string) ([][]float32, error) {
			out := make([][]float32, len(texts))
			for i := range out {
				out[i] = []float32{float32(i), 0, 0}
			}
			return out, nil
		},
		RewriteFn: func(ctx context.Context, q string) (string, error) {
			return `{"semantic_query":"` + q + `"}`, nil
		},
	}
	vecs, err := fc.Embed(ctx, []string{"a", "b"})
	if err != nil || len(vecs) != 2 || vecs[1][0] != 1 {
		t.Fatalf("embed: %v %v", err, vecs)
	}
	out, err := fc.Rewrite(ctx, "hello")
	if err != nil || out != `{"semantic_query":"hello"}` {
		t.Fatalf("rewrite: %v %q", err, out)
	}
}
