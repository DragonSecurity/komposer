package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	unitName   = "komposer.service"
	unitPath   = "/etc/systemd/system/" + unitName
	defaultBin = "/usr/local/bin/komposer"
	// envFile carries KOMPOSER_TOKEN when the installer is given one, so the
	// token never appears in the unit (world-readable) or in `ps`.
	envFile = "/etc/komposer/env"
)

// install installs komposer as a systemd service, or upgrades an existing
// install: settings not passed on the command line are kept from the current
// unit, so `komposer install` with a new binary is the whole upgrade.
func install(argv []string) error {
	var cfg serverFlags
	fs := flag.NewFlagSet("komposer install", flag.ExitOnError)
	cfg.register(fs, "/var/lib/komposer")
	binPath := fs.String("bin", defaultBin, "where to install the binary")
	noStart := fs.Bool("no-start", false, "install and enable the service, but do not start or restart it")
	force := fs.Bool("force", false, "use -data even if it looks like the wrong directory")
	_ = fs.Parse(argv)
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := checkSystemd(); err != nil {
		return err
	}

	// Upgrade: keep the existing unit's settings unless overridden.
	existing, err := os.ReadFile(unitPath)
	upgrading := err == nil
	if upgrading {
		prev, err := flagsFromUnit(string(existing))
		if err != nil {
			return fmt.Errorf("read %s: %w", unitPath, err)
		}
		set := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
		cfg = mergeFlags(prev, cfg, set)
	}
	if cfg.dataDir, err = filepath.Abs(cfg.dataDir); err != nil {
		return err
	}
	prevData := ""
	if upgrading {
		if prev, err := flagsFromUnit(string(existing)); err == nil {
			prevData = prev.dataDir
		}
	}
	notice, err := checkDataDir(cfg.dataDir, prevData)
	if err != nil && !*force {
		return fmt.Errorf("%w (pass -force if this is really what you want)", err)
	}
	if notice != "" {
		fmt.Println(notice)
	}

	// A komposer running outside systemd would fight the service for its port
	// and for the firewall table.
	for _, p := range runningKomposers() {
		if p.managed {
			continue
		}
		msg := fmt.Sprintf("komposer is already running outside systemd (pid %d: %s). Stop it first", p.pid, strings.Join(p.args, " "))
		if p.dataDir != "" && p.dataDir != cfg.dataDir {
			msg += fmt.Sprintf(". It uses data dir %s; to keep its stacks and firewall state, install with -data %s", p.dataDir, p.dataDir)
		}
		return errors.New(msg)
	}
	if !upgrading && !*noStart {
		if ln, err := net.Listen("tcp", cfg.listen); err != nil {
			return fmt.Errorf("cannot listen on %s: %v", cfg.listen, err)
		} else {
			ln.Close()
		}
	}

	if err := installBinary(*binPath); err != nil {
		return fmt.Errorf("install binary: %w", err)
	}
	if tok := os.Getenv("KOMPOSER_TOKEN"); tok != "" {
		if err := os.MkdirAll(filepath.Dir(envFile), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(envFile, []byte("KOMPOSER_TOKEN="+tok+"\n"), 0o600); err != nil {
			return err
		}
	}
	if err := writeFileAtomic(unitPath, []byte(renderUnit(*binPath, cfg)), 0o644); err != nil {
		return fmt.Errorf("write unit: %w", err)
	}
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	if err := systemctl("enable", unitName); err != nil {
		return err
	}

	verb := "Installed"
	if upgrading {
		verb = "Upgraded"
	}
	if *noStart {
		fmt.Printf("%s %s (not started: systemctl start komposer)\n", verb, unitName)
		return nil
	}
	if err := systemctl("restart", unitName); err != nil {
		return err
	}
	url := "http://" + healthHost(cfg.listen)
	if err := waitHealthy(url+"/api/openapi.json", 20*time.Second); err != nil {
		out, _ := exec.Command("journalctl", "-u", unitName, "-n", "30", "--no-pager").CombinedOutput()
		return fmt.Errorf("the service did not come up: %v\n\n%s", err, out)
	}

	token := filepath.Join(cfg.dataDir, "token")
	if os.Getenv("KOMPOSER_TOKEN") != "" {
		token = envFile + " (KOMPOSER_TOKEN)"
	}
	fmt.Printf(`%s and running.
  service   %s (systemctl status komposer, journalctl -u komposer -f)
  binary    %s
  data      %s
  token     %s
  listening %s
To upgrade later, run the new binary's "install" again; it keeps these settings.
`, verb, unitPath, *binPath, cfg.dataDir, token, url)
	return nil
}

// uninstall stops and removes the service. Binary, data and firewall rules
// stay: removing those is a separate, deliberate step.
func uninstall(argv []string) error {
	fs := flag.NewFlagSet("komposer uninstall", flag.ExitOnError)
	_ = fs.Parse(argv)
	if err := checkSystemd(); err != nil {
		return err
	}
	unit, err := os.ReadFile(unitPath)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s is not installed", unitName)
	}
	cfg, _ := flagsFromUnit(string(unit))
	if err := systemctl("disable", "--now", unitName); err != nil {
		return err
	}
	if err := os.Remove(unitPath); err != nil {
		return err
	}
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	fmt.Printf(`Removed %s. Left in place:
  binary          %s
  data            %s
  firewall rules  still loaded until reboot; remove now with: nft delete table inet komposer
  token env file  %s (if it exists)
`, unitName, defaultBin, cfg.dataDir, envFile)
	return nil
}

func checkSystemd() error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("install needs Linux with systemd; this is %s", runtime.GOOS)
	}
	if os.Geteuid() != 0 {
		return errors.New("run as root (sudo): installing a system service writes to /etc and /usr/local/bin")
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return errors.New("systemd is not running on this host")
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return errors.New("systemctl not found")
	}
	return nil
}

func systemctl(args ...string) error {
	out, err := exec.Command("systemctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, bytes.TrimSpace(out))
	}
	return nil
}

// installBinary copies the running executable to dst. Write then rename, so
// replacing the binary of a running service is safe.
func installBinary(dst string) error {
	src, err := os.Executable()
	if err != nil {
		return err
	}
	if src, err = filepath.EvalSymlinks(src); err != nil {
		return err
	}
	if d, err := filepath.EvalSymlinks(dst); err == nil && d == src {
		return nil // already running the installed binary
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// renderUnit builds the systemd unit. Every argument is quoted for systemd,
// so values with spaces (-nft "sudo -n nft") survive.
func renderUnit(bin string, cfg serverFlags) string {
	argv := append([]string{bin}, cfg.args()...)
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = systemdQuote(a)
	}
	return fmt.Sprintf(`# Written by "komposer install". Re-run it to change settings or upgrade;
# edits made here are replaced.
[Unit]
Description=komposer: docker compose stacks and host firewall
After=network-online.target docker.service
Wants=network-online.target
Requires=docker.service

[Service]
ExecStart=%s
EnvironmentFile=-%s
# Restarting matters for the firewall: after a crash during an apply's
# confirmation window, the next start rolls the unconfirmed rules back. A
# start at boot also reloads the confirmed rules (nftables keeps none).
Restart=always
RestartSec=2
# Let running compose operations finish on stop.
TimeoutStopSec=120

[Install]
WantedBy=multi-user.target
`, strings.Join(quoted, " "), envFile)
}

func systemdQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`)
	return `"` + r.Replace(s) + `"`
}

// flagsFromUnit reads the settings back out of a unit renderUnit wrote.
func flagsFromUnit(unit string) (serverFlags, error) {
	var line string
	for l := range strings.SplitSeq(unit, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "ExecStart="); ok {
			line = v
		}
	}
	if line == "" {
		return serverFlags{}, errors.New("no ExecStart line")
	}
	words, err := systemdSplit(line)
	if err != nil {
		return serverFlags{}, err
	}
	var cfg serverFlags
	fs := flag.NewFlagSet("unit", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfg.register(fs, "/var/lib/komposer")
	if len(words) > 0 {
		words = words[1:] // the binary
	}
	return cfg, fs.Parse(words)
}

func systemdSplit(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inQuote, have := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inQuote && c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
		case (c == '%' || c == '$') && i+1 < len(s) && s[i+1] == c:
			i++
			cur.WriteByte(c)
			have = true
		case c == '"':
			inQuote, have = !inQuote, true
		case !inQuote && (c == ' ' || c == '\t'):
			if have {
				words = append(words, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteByte(c)
			have = true
		}
	}
	if inQuote {
		return nil, errors.New("unterminated quote")
	}
	if have {
		words = append(words, cur.String())
	}
	return words, nil
}

// mergeFlags keeps prev's value for every flag not explicitly set.
func mergeFlags(prev, given serverFlags, set map[string]bool) serverFlags {
	pick := func(name, p, g string) string {
		if set[name] {
			return g
		}
		return p
	}
	return serverFlags{
		listen:  pick("listen", prev.listen, given.listen),
		dataDir: pick("data", prev.dataDir, given.dataDir),
		network: pick("network", prev.network, given.network),
		docker:  pick("docker", prev.docker, given.docker),
		nft:     pick("nft", prev.nft, given.nft),
		backups: pick("backups", prev.backups, given.backups),
	}
}

// healthHost turns a listen address into one to connect to.
func healthHost(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return net.JoinHostPort(host, port)
}

func waitHealthy(url string, within time.Duration) error {
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(within)
	var last error
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			err = fmt.Errorf("%s answered %s", url, resp.Status)
		}
		last = err
		time.Sleep(500 * time.Millisecond)
	}
	return last
}

type komposerProc struct {
	pid     int
	args    []string
	dataDir string
	managed bool // running as komposer.service
}

// runningKomposers lists other komposer server processes (Linux /proc).
func runningKomposers() []komposerProc {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []komposerProc
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
		if err != nil || filepath.Base(strings.TrimSuffix(exe, " (deleted)")) != "komposer" {
			continue
		}
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		if len(args) > 1 && (args[1] == "install" || args[1] == "uninstall" || args[1] == "openapi") {
			continue
		}
		p := komposerProc{pid: pid, args: args}
		cg, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
		p.managed = strings.Contains(string(cg), "/"+unitName)
		var cfg serverFlags
		fs := flag.NewFlagSet("proc", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		cfg.register(fs, "./data")
		if fs.Parse(args[1:]) == nil {
			if !filepath.IsAbs(cfg.dataDir) {
				if cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid)); err == nil {
					cfg.dataDir = filepath.Join(cwd, cfg.dataDir)
				}
			}
			p.dataDir = cfg.dataDir
		}
		out = append(out, p)
	}
	return out
}

// checkDataDir catches the easy mistake of pointing -data one level too high
// or low: komposer would start on an empty database, show no stacks, and
// create a second token and root stack beside the real ones. It returns a
// notice for an intended move, or an error for a likely mistake.
func checkDataDir(dir, prev string) (string, error) {
	has := func(d string) bool {
		_, err := os.Stat(filepath.Join(d, "komposer.db"))
		return err == nil
	}
	if has(dir) {
		if prev != "" && filepath.Clean(prev) != filepath.Clean(dir) {
			return fmt.Sprintf("Data directory changes from %s to %s.", prev, dir), nil
		}
		return "", nil
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if e.IsDir() && has(filepath.Join(dir, e.Name())) {
				return "", fmt.Errorf("%s has no komposer.db, but %s does: did you mean -data %s?",
					dir, filepath.Join(dir, e.Name()), filepath.Join(dir, e.Name()))
			}
		}
	}
	if prev != "" && has(prev) {
		return "", fmt.Errorf("%s has no komposer.db, but the current data directory %s does: installing would start komposer empty", dir, prev)
	}
	return "", nil // a genuinely new install
}
