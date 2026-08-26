// Package traffic turns observed HTTP exchanges into evidence that can be
// reconciled against a spec derived from source code.
//
// Traffic answers the questions static analysis cannot: which enum values are
// actually in circulation, which fields are nullable in practice, and what real
// error bodies look like.
package traffic

import (
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Exchange is one observed request/response pair.
type Exchange struct {
	Method   string
	Path     string
	Query    map[string][]string
	ReqMime  string
	ReqBody  []byte
	Status   int
	RespMime string
	RespBody []byte
	Source   string // file the exchange was loaded from
}

// Key identifies the exchange by method and concrete path.
func (e Exchange) Key() string { return e.Method + " " + e.Path }

// isJSON reports whether a mime type carries a JSON payload.
func isJSON(mime string) bool {
	mime = strings.ToLower(strings.TrimSpace(strings.SplitN(mime, ";", 2)[0]))
	return mime == "application/json" || strings.HasSuffix(mime, "+json")
}

// Load reads exchanges from a HAR file, or from every .har file in a directory.
func Load(path string) ([]Exchange, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("read traffic: %w", err)
	}
	if !info.IsDir() {
		return loadFile(path)
	}

	var all []Exchange
	err = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".har") {
			return nil
		}
		ex, err := loadFile(p)
		if err != nil {
			return err
		}
		all = append(all, ex...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Key() < all[j].Key() })
	return all, nil
}

func loadFile(path string) ([]Exchange, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return ParseHAR(data, filepath.Base(path))
}

// splitURL extracts the path and query from a request URL, tolerating both
// absolute and origin-relative forms.
func splitURL(raw string) (path string, query map[string][]string, err error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", nil, err
	}
	path = u.Path
	if path == "" {
		path = "/"
	}
	return path, u.Query(), nil
}
