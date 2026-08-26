package traffic

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// harFile is the subset of the HAR 1.2 schema that Scribe consumes.
type harFile struct {
	Log struct {
		Entries []harEntry `json:"entries"`
	} `json:"log"`
}

type harEntry struct {
	Request struct {
		Method      string      `json:"method"`
		URL         string      `json:"url"`
		QueryString []harNamed  `json:"queryString"`
		PostData    harPostData `json:"postData"`
	} `json:"request"`
	Response struct {
		Status  int        `json:"status"`
		Content harContent `json:"content"`
	} `json:"response"`
}

type harNamed struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type harPostData struct {
	MimeType string `json:"mimeType"`
	Text     string `json:"text"`
}

type harContent struct {
	MimeType string `json:"mimeType"`
	Text     string `json:"text"`
	Encoding string `json:"encoding"`
}

// ParseHAR converts a HAR 1.2 document into exchanges. Entries that carry no
// usable JSON are still returned, because their status codes are evidence.
func ParseHAR(data []byte, source string) ([]Exchange, error) {
	var har harFile
	if err := json.Unmarshal(data, &har); err != nil {
		return nil, fmt.Errorf("parse %s: %w", source, err)
	}
	if len(har.Log.Entries) == 0 {
		return nil, fmt.Errorf("parse %s: no entries found; is this a HAR file?", source)
	}

	out := make([]Exchange, 0, len(har.Log.Entries))
	for i, e := range har.Log.Entries {
		path, query, err := splitURL(e.Request.URL)
		if err != nil {
			return nil, fmt.Errorf("parse %s entry %d: %w", source, i, err)
		}
		// The explicit queryString array wins when present; some tools omit it.
		if len(e.Request.QueryString) > 0 {
			query = map[string][]string{}
			for _, q := range e.Request.QueryString {
				query[q.Name] = append(query[q.Name], q.Value)
			}
		}

		out = append(out, Exchange{
			Method:   strings.ToUpper(e.Request.Method),
			Path:     path,
			Query:    query,
			ReqMime:  e.Request.PostData.MimeType,
			ReqBody:  []byte(e.Request.PostData.Text),
			Status:   e.Response.Status,
			RespMime: e.Response.Content.MimeType,
			RespBody: decodeContent(e.Response.Content),
			Source:   source,
		})
	}
	return out, nil
}

// decodeContent undoes the base64 encoding HAR uses for binary-ish bodies.
func decodeContent(c harContent) []byte {
	if c.Encoding == "base64" {
		if decoded, err := base64.StdEncoding.DecodeString(c.Text); err == nil {
			return decoded
		}
	}
	return []byte(c.Text)
}

// MarshalHAR renders exchanges as a HAR 1.2 document, used by scribe capture.
func MarshalHAR(exchanges []Exchange) ([]byte, error) {
	var har harFile
	for _, e := range exchanges {
		var entry harEntry
		entry.Request.Method = e.Method
		entry.Request.URL = e.Path
		if len(e.Query) > 0 {
			entry.Request.URL += "?" + encodeQuery(e.Query)
			for name, values := range e.Query {
				for _, v := range values {
					entry.Request.QueryString = append(entry.Request.QueryString, harNamed{Name: name, Value: v})
				}
			}
		}
		entry.Request.PostData = harPostData{MimeType: e.ReqMime, Text: string(e.ReqBody)}
		entry.Response.Status = e.Status
		entry.Response.Content = harContent{MimeType: e.RespMime, Text: string(e.RespBody)}
		har.Log.Entries = append(har.Log.Entries, entry)
	}

	doc := map[string]any{
		"log": map[string]any{
			"version": "1.2",
			"creator": map[string]any{"name": "scribe", "version": "0.4"},
			"entries": har.Log.Entries,
		},
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func encodeQuery(q map[string][]string) string {
	var parts []string
	for name, values := range q {
		for _, v := range values {
			parts = append(parts, name+"="+v)
		}
	}
	return strings.Join(parts, "&")
}
