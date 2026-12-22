package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Settings say when to back up and where to. The secrets are never returned
// by the API.
type Settings struct {
	Enabled         bool   `json:"enabled" doc:"Back up every night"`
	Time            string `json:"time" doc:"HH:MM, in the host's time zone"`
	Repository      string `json:"repository" doc:"s3:https://host/bucket/folder"`
	Region          string `json:"region"`
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
	Password        string `json:"password"`
	KeepDaily       int    `json:"keepDaily"`
	KeepWeekly      int    `json:"keepWeekly"`
	KeepMonthly     int    `json:"keepMonthly"`
	// SavedAt stops a newly set time from counting as already missed.
	SavedAt time.Time `json:"savedAt"`
}

func defaultSettings() Settings {
	return Settings{Time: "02:30", KeepDaily: 7, KeepWeekly: 5, KeepMonthly: 12}
}

var (
	timeRe   = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	regionRe = regexp.MustCompile(`^[a-z0-9-]*$`)
)

func (s Settings) connectable() error {
	switch {
	case s.Repository == "":
		return invalid("set the repository first")
	case s.AccessKeyID == "" || s.SecretAccessKey == "":
		return invalid("set the access key and its secret first")
	case s.Password == "":
		return invalid("set the encryption password first")
	}
	return nil
}

func (s Settings) validate() error {
	if !timeRe.MatchString(s.Time) {
		return invalid("time must be HH:MM, such as 02:30")
	}
	if s.Repository != "" {
		rest, ok := strings.CutPrefix(s.Repository, "s3:")
		u, err := url.Parse(rest)
		if !ok || err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
			u.User != nil || strings.Trim(u.Path, "/") == "" || strings.ContainsAny(rest, " \n\r\t") {
			return invalid("repository must look like s3:https://s3.us-east-1.amazonaws.com/my-bucket/komposer")
		}
	}
	for _, v := range []string{s.AccessKeyID, s.SecretAccessKey, s.Password} {
		if strings.ContainsAny(v, "\x00\n\r") {
			return invalid("keys and the password must be a single line")
		}
	}
	if s.Password != "" && len(s.Password) < 16 {
		return invalid("the encryption password must be at least 16 characters")
	}
	if !regionRe.MatchString(s.Region) {
		return invalid("region must look like us-east-1")
	}
	// Pruning with no daily copies kept would be a way to lose everything.
	if s.KeepDaily < 1 || s.KeepWeekly < 0 || s.KeepMonthly < 0 {
		return invalid("keep at least 1 daily backup")
	}
	if s.Enabled {
		return s.connectable()
	}
	return nil
}

// Usable reports whether the settings are enough to reach a repository.
func (s Settings) Usable() error {
	c := defaultSettings()
	c.Repository, c.Region = strings.TrimRight(strings.TrimSpace(s.Repository), "/"), s.Region
	c.AccessKeyID, c.SecretAccessKey, c.Password = s.AccessKeyID, s.SecretAccessKey, s.Password
	if err := c.connectable(); err != nil {
		return err
	}
	return c.validate()
}

func settingsPath(dataDir string) string { return filepath.Join(dataDir, "backup.json") }

func (s *Service) settingsPath() string { return settingsPath(s.cfg.DataDir) }

func (s *Service) loadSettings() (Settings, error) {
	st, _, err := LoadSettings(s.cfg.DataDir)
	return st, err
}

// LoadSettings reads the settings saved in dataDir, and reports whether any were.
func LoadSettings(dataDir string) (Settings, bool, error) {
	st := defaultSettings()
	b, err := os.ReadFile(settingsPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return st, false, nil
	}
	if err != nil {
		return st, false, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, false, fmt.Errorf("%s: %w", settingsPath(dataDir), err)
	}
	return st, true, nil
}

// SaveSettings stores the settings. An empty secret keeps the saved one.
func (s *Service) SaveSettings(in Settings) error {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	old, err := s.loadSettings()
	if err != nil {
		return err
	}
	in.Repository = strings.TrimRight(strings.TrimSpace(in.Repository), "/")
	if in.SecretAccessKey == "" {
		in.SecretAccessKey = old.SecretAccessKey
	}
	if in.Password == "" {
		in.Password = old.Password
	}
	in.SavedAt = old.SavedAt
	if in.Enabled != old.Enabled || in.Time != old.Time {
		in.SavedAt = s.now()
	}
	if err := in.validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(in, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(s.settingsPath(), func(f *os.File) error { _, err := f.Write(b); return err })
}

// writeFile replaces path (0600) only once write has fully succeeded, so a
// failed export never costs the previous good one.
func writeFile(path string, write func(*os.File) error) error {
	tmp := path + ".partial"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	err = write(f)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	return err
}
