package hub

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/shreyash-lt/Hestia/web"
)

// Server is the hub: REST + WebSocket + the embedded web UI over one port.
type Server struct {
	store  *Store
	broker *broker
	logger *log.Logger
}

// New builds a hub server around an open store.
func New(store *Store) *Server {
	return &Server{store: store, broker: newBroker(), logger: log.Default()}
}

// SetLogger redirects the hub's logging. Tests use it to stay quiet.
func (s *Server) SetLogger(l *log.Logger) { s.logger = l }

func (s *Server) logf(format string, args ...any) {
	if s.logger != nil {
		s.logger.Printf(format, args...)
	}
}

// Handler returns the hub's HTTP handler. Exposed so tests and embedded uses
// can serve the hub without binding a port.
func (s *Server) Handler() http.Handler { return s.routes() }

// Store exposes the underlying storage (used by CLI commands that run
// in-process against a local data dir).
func (s *Server) Store() *Store { return s.store }

// Online reports whether a daemon for the given role is connected.
func (s *Server) Online(sessionID, role string) bool { return s.broker.roleOnline(sessionID, role) }

// Serve runs the hub until ctx is cancelled. It returns the actual bound
// address through addrOut before serving, so tests and the tunnel can use an
// ephemeral port.
func (s *Server) Serve(ctx context.Context, port int, addrOut chan<- string) error {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return fmt.Errorf("listen on port %d: %w", port, err)
	}
	if addrOut != nil {
		addrOut <- ln.Addr().String()
	}

	srv := &http.Server{
		Handler:           s.routes(),
		ReadHeaderTimeout: 15 * time.Second,
		// No WriteTimeout: WebSocket connections are long-lived by design.
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("hub shutdown: %v", err)
		}
	}()

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// uiHandler serves the embedded single-page UI.
func (s *Server) uiHandler() http.Handler {
	sub, err := fs.Sub(web.FS, ".")
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "ui unavailable: "+err.Error(), http.StatusInternalServerError)
		})
	}
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Everything that is not a known asset renders the app shell, so the
		// UI can be opened at /<session-id> directly.
		if r.URL.Path != "/" {
			if _, err := fs.Stat(sub, r.URL.Path[1:]); err != nil {
				r = r.Clone(r.Context())
				r.URL.Path = "/"
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		files.ServeHTTP(w, r)
	})
}
