package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/DragonSecurity/komposer/internal/backup"
	"github.com/DragonSecurity/komposer/internal/compose"
	"github.com/DragonSecurity/komposer/internal/restore"
)

// restoreCmd runs `komposer restore`. Only -check exists so far.
func restoreCmd(argv []string) error {
	fs := flag.NewFlagSet("komposer restore", flag.ExitOnError)
	check := fs.Bool("check", false, "fetch a backup into a temporary folder and report whether it could restore this host; changes nothing")
	snapshot := fs.String("snapshot", "latest", "which backup, by ID")
	dataDir := fs.String("data", defaultDataDir(), "data directory whose saved backup settings to use, if no RESTIC_REPOSITORY is set")
	dockerBin := fs.String("docker", env("KOMPOSER_DOCKER", "docker"), "docker binary")
	tempDir := fs.String("temp", "", "where to put the copy while checking; must hold the whole backup plus 1 GiB (default $TMPDIR or /tmp)")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), `Usage: komposer restore -check [flags]

Checks that a backup could rebuild this host, without changing anything. The
repository comes from RESTIC_REPOSITORY, RESTIC_PASSWORD, AWS_ACCESS_KEY_ID,
AWS_SECRET_ACCESS_KEY and AWS_DEFAULT_REGION, else from the backup settings in
-data, else from questions.

Flags:
`)
		fs.PrintDefaults()
	}
	_ = fs.Parse(argv)
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if !*check {
		return errors.New("only `komposer restore -check` exists so far; to restore, follow docs/restore.md")
	}
	// The backup's files keep their owners, which only root can set or remove.
	if runtime.GOOS == "linux" && os.Geteuid() != 0 {
		return errors.New("run as root (sudo): the backup's files keep their owners")
	}

	st, from, err := restoreSettings(*dataDir, os.Stdin, os.Stderr)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Repository %s (settings from %s)\n", st.Repository, from)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runner := &compose.Runner{Docker: *dockerBin}
	rep, err := restore.Check(ctx, restore.Options{
		Fetcher:  backup.Fetcher{Docker: *dockerBin, Settings: st},
		Snapshot: *snapshot,
		Config: func(ctx context.Context, t compose.Target) ([]byte, error) {
			b, _, err := runner.Config(ctx, t)
			return b, err
		},
		TempDir:  *tempDir,
		Progress: os.Stderr,
	})
	if err != nil {
		return err
	}
	printReport(os.Stdout, rep, time.Now())
	if n := len(rep.Problems); n > 0 {
		return fmt.Errorf("a restore from this backup would not finish: %d %s", n, plural(n, "problem", "problems"))
	}
	return nil
}

// defaultDataDir is the installed service's data directory, if there is one.
func defaultDataDir() string {
	if unit, err := os.ReadFile(unitPath); err == nil {
		if cfg, err := flagsFromUnit(string(unit)); err == nil {
			return cfg.dataDir
		}
	}
	return env("KOMPOSER_DATA", "/var/lib/komposer")
}

// restoreSettings finds the repository settings: from the environment, else
// those saved in dataDir, else by asking. Secrets are never taken from flags,
// so they stay out of the process list and the shell history.
func restoreSettings(dataDir string, in *os.File, out io.Writer) (backup.Settings, string, error) {
	st := backup.Settings{
		Repository: os.Getenv("RESTIC_REPOSITORY"), Password: os.Getenv("RESTIC_PASSWORD"),
		AccessKeyID: os.Getenv("AWS_ACCESS_KEY_ID"), SecretAccessKey: os.Getenv("AWS_SECRET_ACCESS_KEY"),
		Region: os.Getenv("AWS_DEFAULT_REGION"),
	}
	from := "the environment"
	if st.Repository == "" {
		saved, ok, err := backup.LoadSettings(dataDir)
		switch {
		case err != nil && !errors.Is(err, os.ErrPermission):
			return st, "", err
		case ok && saved.Usable() == nil:
			return saved, settingsFile(dataDir), nil
		}
		from = "questions"
	}
	if st.Usable() == nil {
		return st, from, nil
	}
	if !term.IsTerminal(int(in.Fd())) {
		if st.Repository != "" {
			return st, "", st.Usable()
		}
		return st, "", errors.New("set RESTIC_REPOSITORY, RESTIC_PASSWORD, AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, or run this in a terminal to be asked")
	}
	r := bufio.NewReader(in)
	ask := func(v *string, label string, secret bool) error {
		if *v != "" {
			return nil
		}
		fmt.Fprintf(out, "%s: ", label)
		if secret {
			b, err := term.ReadPassword(int(in.Fd()))
			fmt.Fprintln(out)
			*v = strings.TrimSpace(string(b))
			return err
		}
		line, err := r.ReadString('\n')
		*v = strings.TrimSpace(line)
		if err == io.EOF && *v != "" {
			err = nil
		}
		return err
	}
	for _, q := range []struct {
		v      *string
		label  string
		secret bool
	}{
		{&st.Repository, "Repository (s3:https://host/bucket/folder)", false},
		{&st.Region, "Region (Enter for none)", false},
		{&st.AccessKeyID, "Access key ID", false},
		{&st.SecretAccessKey, "Secret access key", true},
		{&st.Password, "Encryption password", true},
	} {
		if err := ask(q.v, q.label, q.secret); err != nil {
			return st, "", err
		}
	}
	if err := st.Usable(); err != nil {
		return st, "", err
	}
	return st, from, nil
}

func settingsFile(dataDir string) string { return strings.TrimRight(dataDir, "/") + "/backup.json" }

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func printReport(w io.Writer, rep restore.Report, now time.Time) {
	fmt.Fprintf(w, "\nBackup %s, made %s (%s)\n", rep.Snapshot.ID[:min(8, len(rep.Snapshot.ID))],
		rep.Snapshot.Time.Local().Format(time.DateTime), ago(now.Sub(rep.Snapshot.Time)))
	if m := rep.Manifest; m != nil {
		fmt.Fprintf(w, "By komposer %s, listening on %s, data in %s, network %q\n", orUnknown(m.Version), orUnknown(m.Listen), orUnknown(m.Data), m.Network)
	}

	fmt.Fprintln(w, "\nStacks, in restore order")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, s := range rep.Stacks {
		var parts []string
		for _, e := range s.Exports {
			switch {
			case e.Time.IsZero():
				parts = append(parts, e.Name+" MISSING")
			default:
				p := fmt.Sprintf("%s (%s", e.Name, e.Time.Local().Format("2006-01-02 15:04"))
				if e.Stale {
					p += ", OLD"
				}
				if !e.Restore {
					p += ", no restore command"
				}
				parts = append(parts, p+")")
			}
		}
		exports := "no exports"
		if len(parts) > 0 {
			exports = strings.Join(parts, ", ")
		}
		fmt.Fprintf(tw, "  %s\t%s\n", s.Name, exports)
	}
	tw.Flush()

	if len(rep.HostFiles) > 0 {
		fmt.Fprintln(w, "\nFiles mounted from the host, which backups do not include. Keep your own copy of any you made, such as a key")
		tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, h := range rep.HostFiles {
			state := "on this host"
			if !h.Present {
				state = "MISSING"
			}
			fmt.Fprintf(tw, "  %s\t%s/%s\t%s\n", h.Source, h.Stack, h.Service, state)
		}
		tw.Flush()
	}
	if len(rep.Ignored) > 0 {
		fmt.Fprintf(w, "\nNot restored, because they are not stacks any more: %s\n", strings.Join(rep.Ignored, ", "))
	}
	if rep.FirewallApplies > 0 {
		fmt.Fprintln(w, "\nFirewall: a restore brings the policy back as a draft, to apply on the new host.")
	}
	list := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(w, "\n%s\n", title)
		for _, s := range items {
			fmt.Fprintf(w, "  - %s\n", s)
		}
	}
	list("Warnings", rep.Warnings)
	list("Problems", rep.Problems)
	if len(rep.Problems) == 0 {
		fmt.Fprintln(w, "\nNo problems: this backup has what a restore needs.")
	}
}

func ago(d time.Duration) string {
	switch h := int(d.Hours()); {
	case h < 1:
		return "less than an hour ago"
	case h < 48:
		return fmt.Sprintf("%d %s ago", h, plural(h, "hour", "hours"))
	default:
		return fmt.Sprintf("%d days ago", h/24)
	}
}

func orUnknown(s string) string {
	if s == "" {
		return "?"
	}
	return s
}
