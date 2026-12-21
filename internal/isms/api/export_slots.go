package api

import (
	"log"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// envExportDiagramRenders sets how many exports that draw diagram pictures may
// render at once on this server: a whole number, 0 for no limit, empty for the
// default (half the CPUs available to the process, at least 2: GOMAXPROCS follows
// a container's CPU limit, NumCPU does not). One such render can take several seconds
// of CPU, so without a bound a few readers could keep every CPU busy. It is not
// tied to ISMS_RATE_LIMIT: that guards usage, this guards the CPU.
const envExportDiagramRenders = "ISMS_EXPORT_DIAGRAM_RENDERS"

// exportDiagramRendersFromEnv returns the number of render slots; 0 means no
// limit. An invalid or negative value is logged and replaced by the default.
func exportDiagramRendersFromEnv() int {
	def := max(2, runtime.GOMAXPROCS(0)/2)
	v := strings.TrimSpace(os.Getenv(envExportDiagramRenders))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		log.Printf("export: %s must be a whole number (0 turns the limit off); using %d", envExportDiagramRenders, def)
		return def
	}
	return n
}

// newDiagramRenderSlots makes the slot channel for n slots; nil (no limit) for
// n <= 0.
func newDiagramRenderSlots(n int) chan struct{} {
	if n <= 0 {
		return nil
	}
	return make(chan struct{}, n)
}

// tryTakeDiagramRender takes a render slot without waiting. It returns the
// function that gives the slot back (safe to call more than once), and false when every slot is in use. With
// no slots (nil) it always succeeds.
func (s *Server) tryTakeDiagramRender() (release func(), ok bool) {
	if s.diagramRenders == nil {
		return func() {}, true
	}
	select {
	case s.diagramRenders <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-s.diagramRenders }) }, true
	default:
		return nil, false
	}
}
