package llm_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sandeep2194/kiln-lite/internal/llm"
)

func TestReadSSE(t *testing.T) {
	in := ": comment\nevent: a\ndata: one\n\ndata: two\ndata: three\n\nevent: last\ndata: tail"
	var got []llm.SSEEvent
	if err := llm.ReadSSE(strings.NewReader(in), func(e llm.SSEEvent) error { got = append(got, e); return nil }); err != nil {
		t.Fatal(err)
	}
	want := []llm.SSEEvent{{Name: "a", Data: "one"}, {Data: "two\nthree"}, {Name: "last", Data: "tail"}}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestReadSSEStopsOnCallbackError(t *testing.T) {
	stop := errors.New("stop")
	err := llm.ReadSSE(strings.NewReader("data: x\n\ndata: y\n\n"), func(llm.SSEEvent) error { return stop })
	if !errors.Is(err, stop) {
		t.Fatalf("err = %v", err)
	}
}
