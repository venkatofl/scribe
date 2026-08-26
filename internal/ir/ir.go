// Package ir defines Scribe's intermediate representation: an API description
// where every fact carries provenance and a confidence score.
package ir

import (
	"sort"
	"strconv"
)

// Source identifies where a fact came from. Ordering matters: later sources
// override earlier ones during reconciliation.
type Source string

const (
	SourceAST     Source = "ast"
	SourceDoc     Source = "doc"
	SourceTraffic Source = "traffic"
	SourceHuman   Source = "human"
)

// Rank returns the reconciliation precedence of a source.
func (s Source) Rank() int {
	switch s {
	case SourceAST:
		return 1
	case SourceDoc:
		return 2
	case SourceTraffic:
		return 3
	case SourceHuman:
		return 4
	}
	return 0
}

// Provenance cites the exact origin of a fact so the review UI can link back to it.
type Provenance struct {
	Source Source `json:"source"`
	File   string `json:"file,omitempty"`
	Line   int    `json:"line,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Location renders the origin for display. Sources without line numbers, such
// as captured traffic, omit the line suffix.
func (p Provenance) Location() string {
	switch {
	case p.File == "":
		return ""
	case p.Line <= 0:
		return p.File
	}
	return p.File + ":" + strconv.Itoa(p.Line)
}

// Confidence is a 0..1 score. Anything below 0.6 is considered a guess and is
// surfaced for human review rather than emitted silently.
type Confidence float64

const (
	// Certain is used for facts read directly off the AST, like an HTTP method.
	Certain Confidence = 1.0
	// Strong is an explicit annotation in source, e.g. a type hint.
	Strong Confidence = 0.9
	// Moderate is a well-supported inference, e.g. `res.status(201)`.
	Moderate Confidence = 0.7
	// Weak is a structural guess that a human should confirm.
	Weak Confidence = 0.4
	// Unknown means we found the shape but nothing about its contents.
	Unknown Confidence = 0.2
)

// Tracked is embedded in every IR node that can be attributed to a source.
type Tracked struct {
	Confidence Confidence   `json:"confidence"`
	From       []Provenance `json:"from,omitempty"`
}

// Attribute records an additional origin for a fact, keeping the highest confidence seen.
func (t *Tracked) Attribute(p Provenance, c Confidence) {
	t.From = append(t.From, p)
	if c > t.Confidence {
		t.Confidence = c
	}
}

// Schema is a deliberately small subset of JSON Schema, enough for OpenAPI 3.1.
type Schema struct {
	Tracked
	Type       string             `json:"type,omitempty"`
	Format     string             `json:"format,omitempty"`
	Ref        string             `json:"$ref,omitempty"`
	Items      *Schema            `json:"items,omitempty"`
	Properties map[string]*Schema `json:"properties,omitempty"`
	Required   []string           `json:"required,omitempty"`
	Enum       []string           `json:"enum,omitempty"`
	Nullable   bool               `json:"nullable,omitempty"`
	Example    string             `json:"example,omitempty"`
}

// In describes where a parameter is transported.
type In string

const (
	InPath   In = "path"
	InQuery  In = "query"
	InHeader In = "header"
	InCookie In = "cookie"
)

type Param struct {
	Tracked
	Name        string  `json:"name"`
	In          In      `json:"in"`
	Required    bool    `json:"required"`
	Description string  `json:"description,omitempty"`
	Schema      *Schema `json:"schema,omitempty"`
}

type Response struct {
	Tracked
	Status      int     `json:"status"`
	Description string  `json:"description,omitempty"`
	Schema      *Schema `json:"schema,omitempty"`
}

type Operation struct {
	Tracked
	Method      string     `json:"method"`
	Path        string     `json:"path"`
	OperationID string     `json:"operationId,omitempty"`
	Summary     string     `json:"summary,omitempty"`
	Description string     `json:"description,omitempty"`
	Tags        []string   `json:"tags,omitempty"`
	Deprecated  bool       `json:"deprecated,omitempty"`
	Params      []Param    `json:"params,omitempty"`
	RequestBody *Schema    `json:"requestBody,omitempty"`
	Responses   []Response `json:"responses,omitempty"`
}

// Key uniquely identifies an operation across sources.
func (o Operation) Key() string { return o.Method + " " + o.Path }

// Severity classifies a finding.
type Severity string

const (
	SeverityInfo  Severity = "info"
	SeverityWarn  Severity = "warn"
	SeverityError Severity = "error"
)

// Finding is a disagreement or gap that a human should look at. Findings are
// the product: Scribe reports what it does not know instead of inventing it.
type Finding struct {
	Kind      string     `json:"kind"`
	Severity  Severity   `json:"severity"`
	Message   string     `json:"message"`
	Operation string     `json:"operation,omitempty"`
	At        Provenance `json:"at,omitempty"`
}

// API is the reconciled description of a service.
type API struct {
	Title      string             `json:"title"`
	Version    string             `json:"version"`
	Servers    []string           `json:"servers,omitempty"`
	Operations []Operation        `json:"operations"`
	Components map[string]*Schema `json:"components,omitempty"`
	Findings   []Finding          `json:"findings,omitempty"`
}

// Sort produces a stable ordering so successive runs generate diffable output.
func (a *API) Sort() {
	sort.SliceStable(a.Operations, func(i, j int) bool {
		if a.Operations[i].Path != a.Operations[j].Path {
			return a.Operations[i].Path < a.Operations[j].Path
		}
		return methodRank(a.Operations[i].Method) < methodRank(a.Operations[j].Method)
	})
	for i := range a.Operations {
		op := &a.Operations[i]
		sort.SliceStable(op.Params, func(x, y int) bool {
			if op.Params[x].In != op.Params[y].In {
				return op.Params[x].In < op.Params[y].In
			}
			return op.Params[x].Name < op.Params[y].Name
		})
		sort.SliceStable(op.Responses, func(x, y int) bool {
			return op.Responses[x].Status < op.Responses[y].Status
		})
	}
	sort.SliceStable(a.Findings, func(i, j int) bool {
		if a.Findings[i].Severity != a.Findings[j].Severity {
			return a.Findings[i].Severity < a.Findings[j].Severity
		}
		return a.Findings[i].Operation < a.Findings[j].Operation
	})
}

var methodOrder = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"}

func methodRank(m string) int {
	for i, v := range methodOrder {
		if v == m {
			return i
		}
	}
	return len(methodOrder)
}

// MeanConfidence reports the average confidence across every fact in the API,
// not just operation identity. Method and path are almost always certain, so
// averaging operations alone would report a misleadingly high score.
func (a *API) MeanConfidence() Confidence {
	var total Confidence
	var n int
	add := func(c Confidence) {
		total += c
		n++
	}
	for _, op := range a.Operations {
		add(op.Confidence)
		for _, p := range op.Params {
			add(p.Confidence)
			if p.Schema != nil {
				add(p.Schema.Confidence)
			}
		}
		for _, r := range op.Responses {
			add(r.Confidence)
		}
		if op.RequestBody != nil {
			add(op.RequestBody.Confidence)
		}
	}
	if n == 0 {
		return 0
	}
	return total / Confidence(n)
}
