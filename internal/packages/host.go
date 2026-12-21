package packages

import (
	"context"
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/jing2uo/cellar/internal/runner"
)

// hostFlatpak is how `flatpak` is run on the host: from Cellar's own
// sandbox through flatpak-spawn --host (which takes
// --talk-name=org.freedesktop.Flatpak, granted by the user), else directly.
func hostFlatpak() []string {
	if runner.InFlatpak() {
		return []string{"flatpak-spawn", "--host", "flatpak"}
	}
	return []string{"flatpak"}
}

var (
	canStartOnce sync.Once
	canStart     bool
)

// CanStart tells whether a package's apps can be started from here, each
// through `flatpak run`, in the package's own sandbox. Installed on the
// host, cellar runs flatpak itself; from Cellar's Flatpak it takes
// flatpak-spawn --host, which works only with
// --talk-name=org.freedesktop.Flatpak, so that is tried once.
func CanStart() bool {
	canStartOnce.Do(func() {
		if !runner.InFlatpak() {
			_, err := exec.LookPath("flatpak")
			canStart = err == nil
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		canStart = exec.CommandContext(ctx, "flatpak-spawn", "--host", "true").Run() == nil
	})
	return canStart
}

// Start starts one of the package's apps (app: its id; "" the default one)
// as its launcher does, in the package's sandbox, detached. A failure that
// comes at once is waited for a moment so that it can be shown.
func (p *Package) Start(app string) error {
	if err := p.usable(); err != nil {
		return err
	}
	if !CanStart() {
		return errors.New("cannot start apps on the host from here")
	}
	args := hostFlatpak()
	args = append(args, "run")
	if p.Install == "system" {
		args = append(args, "--system")
	} else {
		args = append(args, "--user")
	}
	args = append(args, "--command=cellar", p.ID, "run", "--dialog")
	if app != "" {
		args = append(args, app)
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	errs := &capped{max: 4096}
	cmd.Stderr = errs
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return cliError(err, nil, errs.Bytes())
		}
	case <-time.After(launchWait):
		go func() { <-done }()
	}
	return nil
}
