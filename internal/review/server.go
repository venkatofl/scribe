// Package review serves a local web UI for resolving the facts a scan could
// not determine, writing the answers to scribe.lock.
package review

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/lock"
)

//go:embed index.html
var assets embed.FS

// Threshold is the confidence below which a fact is offered for review.
const Threshold = ir.Confidence(0.6)

// Server renders the review UI and persists answers.
type Server struct {
	api      *ir.API
	lockPath string
	root     string
	frames   []string
	token    string

	mu   sync.Mutex
	file *lock.File
}

// New builds a server over a raw scan result and any existing corrections.
func New(api *ir.API, existing *lock.File, lockPath, root string, frameworks []string) (*Server, error) {
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	if existing == nil {
		existing = &lock.File{Version: 1}
	}
	return &Server{
		api: api, lockPath: lockPath, root: root,
		frames: frameworks, token: token, file: existing,
	}, nil
}

// Token is the per-session secret required by every API call.
func (s *Server) Token() string { return s.token }

// URL is the address a browser should open.
func (s *Server) URL(addr string) string {
	return fmt.Sprintf("http://%s/?token=%s", addr, s.token)
}

// Handler wires the routes, rejecting non-local and untokened requests.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /api/state", s.requireToken(s.handleState))
	mux.HandleFunc("POST /api/lock", s.requireToken(s.handleSave))
	return localOnly(mux)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	page, err := assets.ReadFile("index.html")
	if err != nil {
		http.Error(w, "ui missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(page)
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	state := s.buildState()
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(state)
}

func (s *Server) handleSave(w http.ResponseWriter, r *http.Request) {
	var payload savePayload
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&payload); err != nil {
		http.Error(w, "invalid payload: "+err.Error(), http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	next := payload.toLock(s.file)
	if err := lock.Save(s.lockPath, next); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.file = next

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"saved":      s.lockPath,
		"operations": len(next.Operations),
		"ignored":    len(next.Ignore),
	})
}

// --- security -------------------------------------------------------------

func newToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate session token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// requireToken blocks any page on another origin from driving the API, since
// this server writes files on the developer's machine.
func (s *Server) requireToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("X-Scribe-Token")
		if got == "" {
			got = r.URL.Query().Get("token")
		}
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
			http.Error(w, "invalid or missing token", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

// localOnly rejects requests whose Host is not loopback, which defeats DNS
// rebinding attacks against a server that edits local files.
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		switch strings.ToLower(strings.Trim(host, "[]")) {
		case "localhost", "127.0.0.1", "::1":
			next.ServeHTTP(w, r)
		default:
			http.Error(w, "scribe review only accepts loopback requests", http.StatusForbidden)
		}
	})
}

// --- state ----------------------------------------------------------------

type state struct {
	Title      string      `json:"title"`
	Root       string      `json:"root"`
	LockPath   string      `json:"lockPath"`
	Frameworks []string    `json:"frameworks"`
	Confidence float64     `json:"confidence"`
	NeedsCount int         `json:"needsCount"`
	Operations []opView    `json:"operations"`
	Orphans    []findingVw `json:"orphans"`
}

type opView struct {
	Key         string      `json:"key"`
	Method      string      `json:"method"`
	Path        string      `json:"path"`
	Summary     string      `json:"summary"`
	Description string      `json:"description"`
	Tags        []string    `json:"tags"`
	Deprecated  bool        `json:"deprecated"`
	Source      string      `json:"source"`
	Confidence  float64     `json:"confidence"`
	Ignored     bool        `json:"ignored"`
	Needs       int         `json:"needs"`
	Params      []paramView `json:"params"`
	Responses   []respView  `json:"responses"`
	Body        *bodyView   `json:"body"`
	Findings    []findingVw `json:"findings"`
}

type paramView struct {
	Name        string  `json:"name"`
	In          string  `json:"in"`
	Required    bool    `json:"required"`
	Type        string  `json:"type"`
	Description string  `json:"description"`
	Confidence  float64 `json:"confidence"`
	Needs       bool    `json:"needs"`
}

type respView struct {
	Status      int     `json:"status"`
	Description string  `json:"description"`
	Ref         string  `json:"ref"`
	Confidence  float64 `json:"confidence"`
	Needs       bool    `json:"needs"`
}

type bodyView struct {
	Ref        string  `json:"ref"`
	Type       string  `json:"type"`
	Confidence float64 `json:"confidence"`
	Needs      bool    `json:"needs"`
}

type findingVw struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	At       string `json:"at"`
}

// buildState merges the raw scan with existing corrections so the UI shows the
// reviewer's own answers rather than the values they already overrode.
func (s *Server) buildState() state {
	ignored := map[string]bool{}
	for _, key := range s.file.Ignore {
		ignored[key] = true
	}
	byOp := map[string][]findingVw{}
	var orphans []findingVw
	for _, f := range s.api.Findings {
		v := findingVw{Kind: f.Kind, Severity: string(f.Severity), Message: f.Message, At: f.At.Location()}
		if f.Operation == "" {
			orphans = append(orphans, v)
			continue
		}
		byOp[f.Operation] = append(byOp[f.Operation], v)
	}

	out := state{
		Title:      s.api.Title,
		Root:       s.root,
		LockPath:   s.lockPath,
		Frameworks: s.frames,
		Confidence: float64(s.api.MeanConfidence()),
		Orphans:    orphans,
		Operations: []opView{},
	}
	if out.Orphans == nil {
		out.Orphans = []findingVw{}
	}

	for i := range s.api.Operations {
		op := &s.api.Operations[i]
		key := op.Key()
		override := s.file.Operations[key]

		view := opView{
			Key: key, Method: op.Method, Path: op.Path,
			Summary:     pick(override.Summary, op.Summary),
			Description: pick(override.Description, op.Description),
			Tags:        firstNonEmpty(override.Tags, op.Tags),
			Deprecated:  op.Deprecated || (override.Deprecated != nil && *override.Deprecated),
			Confidence:  float64(op.Confidence),
			Ignored:     ignored[key],
			Findings:    byOp[key],
			Params:      []paramView{},
			Responses:   []respView{},
		}
		if view.Tags == nil {
			view.Tags = []string{}
		}
		if view.Findings == nil {
			view.Findings = []findingVw{}
		}
		if len(op.From) > 0 {
			view.Source = op.From[0].Location()
		}

		for _, p := range op.Params {
			po := override.Params[p.Name]
			pv := paramView{
				Name: p.Name, In: string(p.In),
				Required:    p.Required || (po.Required != nil && *po.Required),
				Type:        pick(po.Type, schemaType(p.Schema)),
				Description: pick(po.Description, p.Description),
				Confidence:  float64(p.Confidence),
			}
			pv.Needs = needsParam(p, po)
			if pv.Needs {
				view.Needs++
			}
			view.Params = append(view.Params, pv)
		}

		for _, r := range op.Responses {
			ro := override.Responses[strconv.Itoa(r.Status)]
			rv := respView{
				Status:      r.Status,
				Description: pick(ro.Description, r.Description),
				Ref:         pick(ro.Ref, schemaRef(r.Schema)),
				Confidence:  float64(r.Confidence),
			}
			rv.Needs = r.Confidence < Threshold && ro.Description == nil && ro.Ref == nil
			if rv.Needs {
				view.Needs++
			}
			view.Responses = append(view.Responses, rv)
		}

		if op.RequestBody != nil {
			bo := override.RequestBody
			bv := &bodyView{
				Ref:        schemaRef(op.RequestBody),
				Type:       schemaType(op.RequestBody),
				Confidence: float64(op.RequestBody.Confidence),
			}
			if bo != nil && bo.Ref != nil {
				bv.Ref = *bo.Ref
			}
			bv.Needs = op.RequestBody.Confidence < Threshold && (bo == nil || bo.Ref == nil)
			if bv.Needs {
				view.Needs++
			}
			view.Body = bv
		}

		if !view.Ignored {
			out.NeedsCount += view.Needs
		}
		out.Operations = append(out.Operations, view)
	}

	sort.SliceStable(out.Operations, func(i, j int) bool {
		if out.Operations[i].Needs != out.Operations[j].Needs {
			return out.Operations[i].Needs > out.Operations[j].Needs
		}
		return out.Operations[i].Key < out.Operations[j].Key
	})
	return out
}

func needsParam(p ir.Param, o lock.Param) bool {
	if o.Type != nil || o.Description != nil {
		return false
	}
	if p.Confidence < Threshold {
		return true
	}
	return p.Schema != nil && p.Schema.Confidence < Threshold
}

func schemaType(s *ir.Schema) string {
	if s == nil {
		return ""
	}
	return s.Type
}

func schemaRef(s *ir.Schema) string {
	if s == nil {
		return ""
	}
	return s.Ref
}

func pick(override *string, fallback string) string {
	if override != nil {
		return *override
	}
	return fallback
}

func firstNonEmpty(a, b []string) []string {
	if len(a) > 0 {
		return a
	}
	return b
}

// --- save payload ---------------------------------------------------------

type savePayload struct {
	Ignore     []string              `json:"ignore"`
	Operations map[string]opPayload  `json:"operations"`
	Models     map[string]modPayload `json:"models"`
}

type opPayload struct {
	Summary     string                  `json:"summary"`
	Description string                  `json:"description"`
	Tags        []string                `json:"tags"`
	Deprecated  bool                    `json:"deprecated"`
	Params      map[string]paramPayload `json:"params"`
	Responses   map[string]respPayload  `json:"responses"`
	BodyRef     string                  `json:"bodyRef"`
}

type paramPayload struct {
	Description string `json:"description"`
	Type        string `json:"type"`
	Required    bool   `json:"required"`
	Set         bool   `json:"set"`
}

type respPayload struct {
	Description string `json:"description"`
	Ref         string `json:"ref"`
}

type modPayload struct {
	Properties map[string]string `json:"properties"`
	Required   []string          `json:"required"`
}

// toLock converts the browser payload into a lock file, dropping empty values
// so the file only records answers the reviewer actually gave.
func (p savePayload) toLock(existing *lock.File) *lock.File {
	out := &lock.File{Version: 1, Ignore: p.Ignore}
	sort.Strings(out.Ignore)

	if len(p.Operations) > 0 {
		out.Operations = map[string]lock.Operation{}
	}
	for key, op := range p.Operations {
		entry := lock.Operation{}
		setString(&entry.Summary, op.Summary)
		setString(&entry.Description, op.Description)
		if len(op.Tags) > 0 {
			entry.Tags = op.Tags
		}
		if op.Deprecated {
			d := true
			entry.Deprecated = &d
		}

		for name, param := range op.Params {
			if !param.Set {
				continue
			}
			e := lock.Param{}
			setString(&e.Description, param.Description)
			setString(&e.Type, param.Type)
			required := param.Required
			e.Required = &required
			if entry.Params == nil {
				entry.Params = map[string]lock.Param{}
			}
			entry.Params[name] = e
		}

		for code, resp := range op.Responses {
			if resp.Description == "" && resp.Ref == "" {
				continue
			}
			e := lock.Resp{}
			setString(&e.Description, resp.Description)
			setString(&e.Ref, resp.Ref)
			if entry.Responses == nil {
				entry.Responses = map[string]lock.Resp{}
			}
			entry.Responses[code] = e
		}

		if op.BodyRef != "" {
			ref := op.BodyRef
			entry.RequestBody = &lock.Field{Ref: &ref}
		}

		if isEmptyOverride(entry) {
			continue
		}
		out.Operations[key] = entry
	}
	if len(out.Operations) == 0 {
		out.Operations = nil
	}

	// Models are not editable in the UI yet, so carry them through untouched.
	if existing != nil && len(existing.Models) > 0 {
		out.Models = existing.Models
	}
	return out
}

func isEmptyOverride(o lock.Operation) bool {
	return o.Summary == nil && o.Description == nil && o.Deprecated == nil &&
		len(o.Tags) == 0 && len(o.Params) == 0 && len(o.Responses) == 0 && o.RequestBody == nil
}

func setString(dst **string, v string) {
	if v = strings.TrimSpace(v); v != "" {
		*dst = &v
	}
}
