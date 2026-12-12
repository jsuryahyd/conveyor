package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/JayaSuryaOolio/conveyor/frontend"
	"github.com/JayaSuryaOolio/conveyor/internal/serve"
	"github.com/JayaSuryaOolio/conveyor/internal/ui"
)

func init() {
	register("serve", runServe, "run Conveyor headless (dispatcher included) and serve the UI over HTTP, loopback only")
	register("otp", runOTP, "print a one-time login code for `conveyor serve`")
}

// runServe is the desktop app without a window: the same ui.App (DB, dispatcher, terminals), shown over HTTP.
func runServe(home string, args []string) error {
	fl := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fl.String("addr", "127.0.0.1:7340", "listen address; must be loopback (reach it through ssh -L)")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if !serve.Loopback(*addr) {
		return fmt.Errorf("refusing to listen on %s: this port can run commands as you, so it only binds loopback; tunnel to it (ssh -L 7340:127.0.0.1:7340 host)", *addr)
	}
	assets, err := fs.Sub(frontend.Dist, "dist")
	if err != nil {
		return err
	}
	if _, err := fs.Stat(assets, "index.html"); err != nil {
		fmt.Fprintln(os.Stderr, "warning: this binary was built without the UI (frontend/dist is empty); the API works, the page will not. Build the frontend first, then the CLI.")
	}
	ln, err := net.Listen("tcp", *addr) // before Startup: a taken port should not start a dispatcher
	if err != nil {
		return err
	}
	os.Setenv("CONVEYOR_HOME", home) // App.Startup resolves the home itself
	srv := &serve.Server{Home: home, Assets: assets, Version: ui.Version}
	app := ui.NewApp(srv.Host())
	srv.Target = app
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	app.Startup(ctx)
	defer app.Shutdown(ctx)
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		hs.Close() // not Shutdown: open event streams never go idle
	}()
	fmt.Fprintf(os.Stderr, "conveyor serve: http://%s (home %s); log in with the code from `conveyor otp`\n", ln.Addr(), home)
	if err := hs.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func runOTP(home string, _ []string) error {
	code, err := serve.NewOTP(home, time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintln(out, code)
	return nil
}
