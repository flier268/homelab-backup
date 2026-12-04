package configops

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// decryptedLimit caps what age may write when decrypting: config archives
// are small, and a corrupt or hostile ciphertext must not fill the tmpfs
// before ZIP member validation runs. It is enforced while copying
// age's output. Tests lower it.
var decryptedLimit int64 = 128 * mib

const (
	// archiveLimit caps an encrypted archive copied in from a user path.
	archiveLimit = 128 * mib
	// statusFileTooLarge is the status reported when the plaintext exceeds
	// decryptedLimit (128 + 25, the status of a process killed by SIGXFSZ).
	statusFileTooLarge = 153
)

// ageBinary is the age command; tests may point it at a fake.
var ageBinary = "age"

// requireAge fails when age is not installed.
func requireAge() error {
	if _, err := exec.LookPath(ageBinary); err != nil {
		return die("age is required for config export and import; install the age CLI and make it available on PATH.")
	}
	return nil
}

// encryptArchive encrypts input for the SSH public key recipient into
// output (0600), as `printf '%s\n' "$RECIPIENT" | age --encrypt -R - -o
// OUTPUT INPUT` did.
func encryptArchive(recipient, input, output string) error {
	status, err := tool([]string{ageBinary, "--encrypt", "-R", "-", "-o", output, input},
		strings.NewReader(recipient+"\n"), stdio.Out, stdio.Err)
	if err != nil {
		return err
	}
	if status != 0 {
		return errs.Exit(status)
	}
	return errs.FromOS(os.Chmod(output, 0o600))
}

// decryptWithPastedIdentity runs `age --decrypt -i - INPUT` with the
// terminal as its stdin, so the private key the user pastes goes straight
// to age (echo off) and is never stored, and writes at most
// decryptedLimit bytes of plaintext to output (a new 0600 file). It
// returns age's exit status, or statusFileTooLarge when the plaintext
// exceeds the limit.
func decryptWithPastedIdentity(key, input, output string) (status int, err error) {
	fmt.Fprintf(stdio.Err, "Paste the complete %s, then press Ctrl-D.\n", key)
	fmt.Fprintln(stdio.Err, "The key is passed directly to age and is not stored by backupctl.")
	restore := echoOff()
	defer restore()
	fd, err := unix.Open(output, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return 0, osErr("open", output, err)
	}
	out := os.NewFile(uintptr(fd), output)
	defer out.Close()
	if err := errs.TakeInterrupt(); err != nil {
		return 0, err
	}
	cmd := exec.Command(ageBinary, "--decrypt", "-i", "-", input)
	cmd.Stdin, cmd.Stderr = stdin, stdio.Err
	plaintext, err := cmd.StdoutPipe()
	if err != nil {
		return 0, errs.FromOS(err)
	}
	if err := cmd.Start(); err != nil {
		return 0, errs.FromOS(err)
	}
	type copied struct {
		tooLarge bool
		err      error
	}
	done := make(chan copied, 1)
	go func() {
		n, err := io.Copy(out, io.LimitReader(plaintext, decryptedLimit+1))
		if n > decryptedLimit {
			_ = cmd.Process.Kill()
			_, _ = io.Copy(io.Discard, plaintext)
			done <- copied{tooLarge: true}
			return
		}
		done <- copied{err: err}
	}()
	result, interrupt := errs.Await(done)
	if interrupt != nil {
		_ = cmd.Process.Kill()
		<-done
		_ = cmd.Wait()
		return 0, interrupt
	}
	waitErr := cmd.Wait()
	restore()
	if result.tooLarge {
		fmt.Fprintf(stdio.Err, "ERROR: decrypted archive exceeds the %d MiB limit\n", decryptedLimit/mib)
		return statusFileTooLarge, nil
	}
	if result.err != nil && !errors.Is(result.err, os.ErrClosed) {
		return 0, errs.FromOS(result.err)
	}
	return exitStatus(cmd, waitErr)
}
