package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/jackc/pgservicefile"
	"github.com/radix29/gokit/slicex"
)

// libpq's connection service file (D7). pgMS lists its entries in the
// Connect dialog; reading an entry's settings when connecting is pgx's, so
// the path here must be the one pgx reads (pgconn's defaultSettings).

// ServiceFile is the connection service file a connection reads: the
// PGSERVICEFILE environment variable, else ~/.pg_service.conf — on Windows
// %APPDATA%\postgresql\.pg_service.conf, or ~/.pg_service.conf when that
// does not exist and this does, as pgx falls back. "" when no home
// directory is known.
func ServiceFile() string {
	if p := os.Getenv("PGSERVICEFILE"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	homeFile := ""
	if err == nil {
		homeFile = filepath.Join(home, ".pg_service.conf")
	}
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			p := filepath.Join(appData, "postgresql", ".pg_service.conf")
			if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) && homeFile != "" {
				if _, err := os.Stat(homeFile); err == nil {
					return homeFile
				}
			}
			return p
		}
	}
	return homeFile
}

// ServiceNames is the service file's entries by name, sorted. A missing
// file is no services and no error; an unreadable or malformed one is the
// error, which the Connect dialog reports and lists nothing for.
func ServiceNames() ([]string, error) {
	return serviceNamesIn(ServiceFile())
}

// serviceNamesIn is ServiceNames over the file at path.
func serviceNamesIn(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	sf, err := pgservicefile.ReadServicefile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names := slicex.Map(sf.Services, func(s *pgservicefile.Service) string { return s.Name })
	slices.Sort(names)
	return slices.Compact(names), nil
}
