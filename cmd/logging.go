// Package cmd contains the logging setup for quellog.
//
// We use slog with a small custom handler that produces the same
// "[LEVEL] message" output the project has used historically with
// log.Printf("[INFO] ..."). This keeps user-facing output stable while
// giving us level filtering, a single source of truth for warn/error
// formatting, and a path toward structured/JSON output later.
package cmd

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
)

// prettyHandler renders a slog.Record as "[LEVEL] message key=value..."
// followed by a newline. Attributes are appended in the order they were
// added; groups are flattened into "group.key=value".
type prettyHandler struct {
	mu     *sync.Mutex
	out    io.Writer
	level  slog.Leveler
	attrs  []slog.Attr
	groups []string
}

func newPrettyHandler(out io.Writer, level slog.Leveler) *prettyHandler {
	return &prettyHandler{
		mu:    &sync.Mutex{},
		out:   out,
		level: level,
	}
}

func (h *prettyHandler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= h.level.Level()
}

func (h *prettyHandler) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	fmt.Fprintf(&b, "[%s] %s", r.Level.String(), r.Message)

	prefix := strings.Join(h.groups, ".")
	for _, a := range h.attrs {
		writeAttr(&b, prefix, a)
	}
	r.Attrs(func(a slog.Attr) bool {
		writeAttr(&b, prefix, a)
		return true
	})
	b.WriteByte('\n')

	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := io.WriteString(h.out, b.String())
	return err
}

func (h *prettyHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clone := *h
	clone.attrs = append(append([]slog.Attr{}, h.attrs...), attrs...)
	return &clone
}

func (h *prettyHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	clone := *h
	clone.groups = append(append([]string{}, h.groups...), name)
	return &clone
}

func writeAttr(b *strings.Builder, prefix string, a slog.Attr) {
	if a.Equal(slog.Attr{}) {
		return
	}
	key := a.Key
	if prefix != "" {
		key = prefix + "." + key
	}
	fmt.Fprintf(b, " %s=%v", key, a.Value.Any())
}

// logLevel is a mutable slog.Leveler so the active level can change
// after flag parsing. Initialised to Info; --quiet bumps it to Warn,
// --verbose (future) would lower it to Debug.
var logLevel = new(slog.LevelVar) // zero value = LevelInfo

// initLogger installs the pretty handler as slog's default. The active
// level is read from logLevel each time a record is emitted, so callers
// can flip it (e.g. via --quiet) after Execute() has run.
func initLogger() {
	slog.SetDefault(slog.New(newPrettyHandler(os.Stderr, logLevel)))
}

// setLogLevel changes the package-level log filter at runtime.
// Call this from a Cobra PersistentPreRun once the --quiet/--verbose
// flags are bound and parsed.
func setLogLevel(level slog.Level) {
	logLevel.Set(level)
}

// onceHandler passes on an info or warning record only the first time it
// is seen: a run may detect a file's format more than once, and --follow
// reads the same files again every cycle; either would repeat the notice.
// Errors always pass.
// It sits next to the printing handler, so a record silenced on the way
// (detection run quietly to sort the inputs) does not count as seen.
type onceHandler struct {
	slog.Handler
	seen  *sync.Map
	attrs string
}

func newOnceHandler(h slog.Handler) *onceHandler {
	return &onceHandler{Handler: h, seen: &sync.Map{}}
}

func (h *onceHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level < slog.LevelError {
		var b strings.Builder
		fmt.Fprintf(&b, "%s %s%s", r.Level, r.Message, h.attrs)
		r.Attrs(func(a slog.Attr) bool {
			writeAttr(&b, "", a)
			return true
		})
		if _, seen := h.seen.LoadOrStore(b.String(), struct{}{}); seen {
			return nil
		}
	}
	return h.Handler.Handle(ctx, r)
}

func (h *onceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	var b strings.Builder
	for _, a := range attrs {
		writeAttr(&b, "", a)
	}
	return &onceHandler{Handler: h.Handler.WithAttrs(attrs), seen: h.seen, attrs: h.attrs + b.String()}
}

func (h *onceHandler) WithGroup(name string) slog.Handler {
	return &onceHandler{Handler: h.Handler.WithGroup(name), seen: h.seen, attrs: h.attrs + "/" + name}
}
