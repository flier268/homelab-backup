package web

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/version"
	"github.com/flier268/homelab-backup/internal/web/auth"
	"github.com/flier268/homelab-backup/internal/web/tasks"
)

// Seams replaced by tests.
var (
	geteuid = os.Geteuid
	stdin   = os.Stdin
)

// Usage is the help text of "backupctl web".
const Usage = `usage: backupctl web serve [--task-backend=auto|systemd|child]
       backupctl web passwd [--stdin]
       backupctl web 2fa status|reset
       backupctl web url

  serve    run the web UI (normally the homelab-backup-web service);
           tasks run as transient systemd units (auto: when systemd runs)
           or, with child, as child processes that end with the server
  passwd   set the administrator password (asked twice; --stdin reads one line)
  2fa      status: show the sign-in factors (authenticator app, passkeys);
           reset: remove them all, for a lost phone or passkey (the
           password alone signs in again; set them up again in Settings)
  url      print the address to open in a browser

Settings: ` + "/etc/homelab-backup-web/web.yaml" + ` (listen, idle_timeout, session_max_age,
allow_remote, tls_cert_file, tls_key_file, trusted_hosts, trusted_proxies). The default
listen address is ` + DefaultListen + `; from another computer use an SSH tunnel:
  ssh -L 8765:127.0.0.1:8765 root@server
`

// Command runs "backupctl web ARGS".
func Command(argv []string) error {
	if len(argv) == 0 || argv[0] == "-h" || argv[0] == "--help" {
		if len(argv) == 0 {
			fmt.Fprint(stdio.Err, Usage)
			return errs.Exit(2)
		}
		fmt.Fprint(stdio.Out, Usage)
		return nil
	}
	switch argv[0] {
	case "serve":
		backend := "auto"
		for _, a := range argv[1:] {
			value, ok := strings.CutPrefix(a, "--task-backend=")
			if !ok || (value != "auto" && value != "systemd" && value != "child") {
				return usageError(fmt.Sprintf("web serve: unknown option %s", a))
			}
			backend = value
		}
		if err := requireRoot(); err != nil {
			return err
		}
		return Serve(backend)
	case "task-exec":
		// Hidden: started by the task executors (systemd-run or a child).
		if len(argv) != 2 {
			return usageError("web task-exec takes one task ID")
		}
		if err := requireRoot(); err != nil {
			return err
		}
		exe, err := os.Executable()
		if err != nil {
			return errs.FromOS(err)
		}
		if code := tasks.Exec(tasks.NewStore(filepath.Join(StateDir, "tasks")), argv[1], exe, stdio.Out); code != 0 {
			return errs.Exit(code)
		}
		return nil
	case "passwd":
		fromStdin := false
		for _, a := range argv[1:] {
			if a != "--stdin" {
				return usageError(fmt.Sprintf("web passwd: unknown option %s", a))
			}
			fromStdin = true
		}
		if err := requireRoot(); err != nil {
			return err
		}
		return Passwd(fromStdin)
	case "2fa":
		if len(argv) != 2 || (argv[1] != "status" && argv[1] != "reset") {
			return usageError("web 2fa takes status or reset")
		}
		if err := requireRoot(); err != nil {
			return err
		}
		return TwoFactor(argv[1])
	case "url":
		if err := noArgs(argv); err != nil {
			return err
		}
		// web.yaml lives in a root-only directory.
		if err := requireRoot(); err != nil {
			return err
		}
		settings, err := LoadSettings(SettingsPath())
		if err != nil {
			return err
		}
		fmt.Fprintln(stdio.Out, settings.URL())
		return nil
	}
	return usageError(fmt.Sprintf("web: unknown command %s", argv[0]))
}

func noArgs(argv []string) error {
	if len(argv) > 1 {
		return usageError(fmt.Sprintf("web %s takes no arguments", argv[0]))
	}
	return nil
}

func usageError(message string) error {
	fmt.Fprintf(stdio.Err, "ERROR: %s\n", message)
	fmt.Fprint(stdio.Err, Usage)
	return errs.Exit(2)
}

func requireRoot() error {
	if geteuid() != 0 {
		fmt.Fprintln(stdio.Err, "ERROR: backupctl must run as root")
		return errs.Exit(1)
	}
	return nil
}

// Serve runs the server until SIGINT or SIGTERM, then lets requests in
// flight finish (up to 10 seconds). backend picks the task executor.
func Serve(backend string) error {
	settings, err := LoadSettings(SettingsPath())
	if err != nil {
		return err
	}
	static, built := WebApp()
	server := NewServer(settings, PasswordPath(), static, stdio.Out)
	if !built {
		server.log.Printf("this build has no web app; serving a placeholder page")
	}
	if err := server.chooseExecutor(backend); err != nil {
		return err
	}
	if !server.password.Exists() {
		factors, err := auth.FactorsFile{Path: server.factorsPath}.Load()
		switch {
		case err != nil:
			server.log.Printf("no administrator password is set and %v; run: sudo backupctl web passwd", err)
		case len(factors.Passkeys) == 0:
			server.log.Printf("no administrator password is set; run: sudo backupctl web passwd")
		default:
			server.log.Printf("no administrator password is set; %d passkey(s) sign in", len(factors.Passkeys))
		}
	}

	// cli.HandleInterrupt turned SIGINT into errs.Interrupt; the server
	// handles it itself.
	signal.Reset(os.Interrupt)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	listener, err := net.Listen("tcp", settings.Listen)
	if err != nil {
		return errs.Die(fmt.Sprintf("web: cannot listen on %s: %v", settings.Listen, err))
	}
	httpServer := &http.Server{
		Handler:           server.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          server.log,
	}
	if settings.TLS() {
		certs := &certReloader{certFile: settings.TLSCert, keyFile: settings.TLSKey, log: server.log}
		if err := certs.load(); err != nil {
			_ = listener.Close()
			return errs.Die(fmt.Sprintf("web: cannot load the TLS certificate: %v", err))
		}
		httpServer.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: certs.get}
		listener = tls.NewListener(listener, httpServer.TLSConfig)
	}
	server.log.Printf("backupctl %s listening on %s (open %s)", version.Version, listener.Addr(), settings.URL())

	done := make(chan error, 1)
	go func() { done <- httpServer.Serve(listener) }()
	select {
	case err := <-done:
		return errs.Die(fmt.Sprintf("web: %v", err))
	case <-ctx.Done():
	}
	server.log.Printf("shutting down")
	server.cancelChildTasks(20 * time.Second)
	server.endWizard()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdown); err != nil {
		_ = httpServer.Close()
	}
	if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return errs.Die(fmt.Sprintf("web: %v", err))
	}
	return nil
}

// Passwd sets the administrator password. Existing sessions end, since
// they belong to the previous password file.
func Passwd(fromStdin bool) error {
	var password string
	if fromStdin {
		line, err := readLine(stdin)
		if err != nil {
			return err
		}
		password = line
	} else {
		if !isTerminal(stdin) {
			fmt.Fprintln(stdio.Err, "ERROR: web passwd: stdin is not a terminal; use --stdin to pipe the password")
			return errs.Exit(1)
		}
		first, err := readSecret("New web UI password: ")
		if err != nil {
			return err
		}
		second, err := readSecret("Repeat it: ")
		if err != nil {
			return err
		}
		if first != second {
			fmt.Fprintln(stdio.Err, "ERROR: web passwd: the passwords differ")
			return errs.Exit(1)
		}
		password = first
	}
	if len([]rune(password)) < auth.MinPasswordLength {
		fmt.Fprintf(stdio.Err, "ERROR: web passwd: use at least %d characters\n", auth.MinPasswordLength)
		return errs.Exit(1)
	}
	if err := os.MkdirAll(Dir, 0o700); err != nil {
		return errs.FromOS(err)
	}
	if err := os.Chmod(Dir, 0o700); err != nil {
		return errs.FromOS(err)
	}
	if err := (auth.PasswordFile{Path: PasswordPath()}).Write(password); err != nil {
		return err
	}
	fmt.Fprintf(stdio.Out, "The web UI password is set (%s). Signed-in browsers must sign in again.\n", PasswordPath())
	return nil
}

// TwoFactor shows ("status") or removes ("reset") the sign-in factors.
// A running server reads the file on every sign-in, so a reset applies at
// once; signed-in browsers stay signed in.
func TwoFactor(action string) error {
	file := auth.FactorsFile{Path: FactorsPath()}
	hasPassword := auth.PasswordFile{Path: PasswordPath()}.Exists()
	factors, err := file.Load()
	if err != nil && action == "status" {
		return err
	}
	if action == "reset" {
		if rmErr := os.Remove(file.Path); rmErr != nil {
			if os.IsNotExist(rmErr) {
				fmt.Fprintln(stdio.Out, "No sign-in factors were set; nothing to reset.")
				return nil
			}
			return errs.FromOS(rmErr)
		}
		after := "the password alone signs in."
		if !hasPassword {
			after = "no password is set either, so nobody can sign in; set one: sudo backupctl web passwd"
		}
		if err != nil {
			fmt.Fprintf(stdio.Out, "Removed the unreadable %s; %s\n", file.Path, after)
			return nil
		}
		app := "no authenticator app"
		if factors.TOTP != nil {
			app = "the authenticator app"
		}
		fmt.Fprintf(stdio.Out, "Removed %s and %d passkey(s); %s\n", app, len(factors.Passkeys), after)
		return nil
	}
	if hasPassword {
		fmt.Fprintln(stdio.Out, "Password: set")
	} else {
		fmt.Fprintln(stdio.Out, "Password: none (passkeys only; set one: sudo backupctl web passwd)")
	}
	if factors.TOTP != nil {
		fmt.Fprintf(stdio.Out, "Authenticator app: on (since %s)\n", factors.TOTP.Enabled.Format("2006-01-02 15:04"))
	} else {
		fmt.Fprintln(stdio.Out, "Authenticator app: off")
	}
	fmt.Fprintf(stdio.Out, "Passkeys: %d\n", len(factors.Passkeys))
	for _, p := range factors.Passkeys {
		fmt.Fprintf(stdio.Out, "  %s (%s, added %s)\n", p.Name, p.RPID, p.Created.Format("2006-01-02"))
	}
	return nil
}

func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
	return err == nil
}

// readSecret prompts on stderr and reads a line with echo off.
func readSecret(prompt string) (string, error) {
	fmt.Fprint(stdio.Err, prompt)
	fd := int(stdin.Fd())
	saved, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err == nil {
		quiet := *saved
		quiet.Lflag &^= unix.ECHO
		_ = unix.IoctlSetTermios(fd, unix.TCSETS, &quiet)
		defer func() {
			_ = unix.IoctlSetTermios(fd, unix.TCSETS, saved)
			fmt.Fprintln(stdio.Err)
		}()
	}
	return readLine(stdin)
}

type lineRead struct {
	line string
	err  error
}

// readLine reads one line (without the newline and a trailing CR). The
// wait can be interrupted (Ctrl-C at the prompt). End of input without
// anything read fails.
func readLine(r io.Reader) (string, error) {
	ch := make(chan lineRead, 1)
	go func() {
		var line []byte
		buf := make([]byte, 1)
		for {
			n, err := r.Read(buf)
			if n == 1 {
				if buf[0] == '\n' {
					ch <- lineRead{string(line), nil}
					return
				}
				if len(line) >= 4096 {
					ch <- lineRead{err: errTooLong}
					return
				}
				line = append(line, buf[0])
				continue
			}
			if err != nil {
				if err == io.EOF && len(line) > 0 {
					err = nil
				}
				ch <- lineRead{string(line), err}
				return
			}
		}
	}()
	read, err := errs.Await(ch)
	if err != nil {
		return "", err
	}
	switch {
	case read.err == errTooLong:
		fmt.Fprintln(stdio.Err, "ERROR: web passwd: the password is too long")
		return "", errs.Exit(1)
	case read.err != nil:
		fmt.Fprintln(stdio.Err, "ERROR: web passwd: no password given")
		return "", errs.Exit(1)
	}
	return strings.TrimSuffix(read.line, "\r"), nil
}

var errTooLong = errors.New("line too long")

// chooseExecutor sets the task executor for backend (auto, systemd or
// child). Tasks re-run this very binary ("web task-exec").
func (s *Server) chooseExecutor(backend string) error {
	exe, err := os.Executable()
	if err != nil {
		s.executorProblem = "cannot find the backupctl executable: " + err.Error()
		return nil
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return errs.FromOS(err)
	}
	switch {
	case backend == "child":
		s.SetExecutor(tasks.Child{Exe: exe})
		s.log.Printf("tasks run as child processes; restarting the server ends them")
	case tasks.SystemdAvailable():
		v, err := tasks.SystemdVersion(runner.Run)
		if err == nil && v < tasks.MinSystemd {
			err = errs.Failedf("systemd %d is older than %d", v, tasks.MinSystemd)
		}
		if err != nil {
			if backend == "systemd" {
				return errs.Die("web serve: --task-backend=systemd: " + err.Error())
			}
			s.executorProblem = "tasks need systemd " + fmt.Sprint(tasks.MinSystemd) + " or later (" + err.Error() + "); start the server with --task-backend=child"
			s.log.Printf("%s", s.executorProblem)
			return nil
		}
		s.SetExecutor(tasks.Systemd{Exe: exe, Run: runner.Run})
	case backend == "systemd":
		return errs.Die("web serve: --task-backend=systemd but systemd is not running or systemd-run is missing")
	default:
		s.executorProblem = "tasks need systemd (or start the server with --task-backend=child)"
		s.log.Printf("systemd is not running: %s", s.executorProblem)
	}
	return nil
}
