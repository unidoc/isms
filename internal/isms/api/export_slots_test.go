package api

import (
	"runtime"
	"testing"
)

func TestExportDiagramRendersEnv(t *testing.T) {
	def := max(2, runtime.GOMAXPROCS(0)/2)
	for _, tc := range []struct {
		env  string
		want int
	}{
		{"", def}, {"  ", def}, {"0", 0}, {"3", 3}, {" 5 ", 5}, {"x", def}, {"-1", def}, {"2.5", def},
	} {
		t.Setenv(envExportDiagramRenders, tc.env)
		if got := exportDiagramRendersFromEnv(); got != tc.want {
			t.Errorf("%q: got %d, want %d", tc.env, got, tc.want)
		}
	}
	if def < 2 {
		t.Errorf("default %d below 2", def)
	}
}

func TestNewDiagramRenderSlots(t *testing.T) {
	if newDiagramRenderSlots(0) != nil {
		t.Error("0 must mean no limit (nil)")
	}
	if c := newDiagramRenderSlots(3); cap(c) != 3 {
		t.Errorf("cap = %d, want 3", cap(c))
	}
}
