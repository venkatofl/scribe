# Scribe

**Your API, documented by reality.**

Scribe derives a trustworthy OpenAPI 3.1 spec from the sources that actually
tell the truth — your source code, your docs, and your real traffic — then keeps
it honest as the code changes.

Every fact it emits carries **provenance** (where it came from) and a
**confidence score**. Anything it cannot determine becomes a *finding* for a
human to answer, never a silent guess.

```
scanned 1 files  ·  fastapi  ·  5 operations  ·  mean confidence 89%
observed 12 exchanges  ·  11 matched, 1 unmatched  ·  refined 4 facts

  [high]  GET      /v1/orders             main.py:32
  [high]  POST     /v1/orders             main.py:47
  [high]  GET      /v1/orders/{order_id}  main.py:41

9 findings need review (0 error, 6 warn, 3 info)
  warn  clients send "status" but the handler does not declare it
  warn  response 200 field "total" is not declared nullable but traffic returned null
  warn  traffic returned 404, which the code does not declare
  warn  traffic hit this endpoint but no route was found in the scanned source
```

---

## Why

Hand-written OpenAPI rots. It gets authored once, the code changes weekly, and
the drift is invisible until a customer's integration breaks. Everything
downstream — SDKs, mocks, docs, contract tests — inherits the rot.

Scribe owns the spec so you don't have to. Everything else is a side effect.

|                     | Speakeasy / Fern     | Doc-to-SDK AI tools | **Scribe**                |
| ------------------- | -------------------- | ------------------- | ------------------------- |
| **Input required**  | Hand-written spec    | Prose only          | **Code + docs + traffic** |
| **LLM role**        | None                 | Invents everything  | **Matches & describes**   |
| **Failure mode**    | Spec rots silently   | Plausible fiction   | **Flagged finding**       |
| **Drift detection** | ❌                    | ❌                   | **✅ `scribe diff` in CI** |
| **Privacy**         | Cloud                | Cloud               | **Local-first**           |

---

## Install

Requires **Go 1.25+** and a C toolchain (the parsers are tree-sitter, which uses cgo).

```sh
git clone https://github.com/venkatofl/scribe && cd scribe
go build -o bin/scribe ./cmd/scribe
```

---

## Quick start

```sh
# 1. Derive a spec from your code
scribe scan ./src -out openapi.yaml

# 2. Answer what the code could not tell us
scribe review ./src              # local web UI, writes scribe.lock
scribe scan ./src -out openapi.yaml

# 3. Guard it in CI
scribe diff ./src -baseline openapi.yaml -fail-on breaking

# 4. Generate everything downstream
scribe emit sdk -lang typescript-axios -out ./sdk
```

---

## How it works

Five stages, each of which can be skipped:

**0 — Extract** *(deterministic, no LLM)*
Real parsers read your routes, types, and models. This establishes the endpoint
inventory; no later stage may invent an endpoint that isn't here.

**1 — Enrich** *(local LLM, narrow scope)*
Markdown and docstrings supply descriptions, examples, and tags. The model
**annotates endpoints that already exist** — it never discovers them. Params and
status codes it invents are discarded in code, not just discouraged in the
prompt. This is why a 7B local model is sufficient.

**2 — Observe** *(optional, the differentiator)*
Real request/response pairs resolve what static analysis cannot: enum values in
circulation, fields nullable in practice, real error bodies, shadow endpoints.

**3 — Reconcile**
Where sources agree, confidence rises. Where they disagree, you get a finding —
never a silent overwrite. Traffic *fills gaps* in low-confidence facts but only
*audits* anything the code states confidently.

**4 — Review**
`scribe review` serves a local web UI listing every uncertain fact with its
confidence badge, source citation, and related findings. Answers land in
`scribe.lock`, which outranks every other source, so re-scanning never clobbers
reviewed judgement. `scribe lock init` produces the same skeleton as YAML if you
prefer an editor.

The server binds to loopback only, rejects non-loopback `Host` headers, and
requires a per-session token — it edits files on your machine, so no other origin
can drive it.

**5 — Emit**
Hand off to the tools that already solved codegen.

---

## Commands

| Command                        | Purpose                                                    |
| ------------------------------ | ---------------------------------------------------------- |
| `scribe scan [path]`           | Parse source → OpenAPI 3.1 with confidence scores          |
| `scribe diff [path]`           | Fail CI when the committed spec and the code disagree      |
| `scribe review [path]`         | Resolve unknown facts in a local web UI                    |
| `scribe lock init [path]`      | Generate a `scribe.lock` skeleton of everything unresolved |
| `scribe capture -target <url>` | Record live traffic to a HAR file                          |
| `scribe emit <target>`         | Run SDK / mock / docs / MCP / fuzz generators              |

Exit codes: `0` success · `1` error · `2` usage · `3` differences found.

### Supported frameworks

| Language   | Frameworks                                       |
| ---------- | ------------------------------------------------ |
| Python     | FastAPI, Flask                                   |
| TypeScript | NestJS, Express                                  |
| JavaScript | Express                                          |
| Go         | chi, gin, echo, `net/http` (Go 1.22 mux patterns) |
| Java       | Spring MVC / Spring Boot                         |

### Emit targets

| Target | Tool                                    |
| ------ | --------------------------------------- |
| `sdk`  | `openapi-generator` (50+ languages)     |
| `mock` | Prism                                   |
| `docs` | Scalar                                  |
| `test` | Schemathesis                            |
| `mcp`  | `openapi-mcp-generator`                 |

`scribe emit list` shows which are installed. `-print` shows the command without
running it.

---

## Confidence and provenance

Every emitted fact is annotated:

```yaml
- in: query
  name: status
  schema:
    enum: [cancelled, paid, pending, shipped]
    type: string
    x-scribe-confidence: 0.9
    x-scribe-source:
      - detail: observed in traffic (6 exchanges)
        source: traffic
```

Sources rank `ast` < `doc` < `traffic` < `human`. Use `-min-confidence` to drop
weak facts, or `-annotate=false` for a clean spec.

---

## Drift detection in CI

```yaml
- run: scribe diff ./src -baseline ./openapi.yaml -fail-on breaking
```

```
BREAKING (4)
  x  Order.customer_email          field "customer_email" was removed from model "Order"
  x  Order.total                   field "total" changed from number to string
  x  DELETE /v1/orders/{order_id}  documented operation no longer exists in code
  x  GET /v1/orders [tenant_id]    query parameter exists in code but is not documented

ADDITIVE (2)
  +  POST /v1/orders/{order_id}/refunds  operation exists in code but is missing from the spec
```

Low-confidence inferences are excluded by default (`-min-confidence 0.6`) so CI
only fails on facts Scribe can defend.

---

## Local-first

Enrichment talks to Ollama at `http://localhost:11434`; nothing leaves your
machine. The model's job is summarisation and matching, not architecture, so a
small local model is genuinely sufficient. Cloud models improve quality on messy
docs but are never load-bearing for correctness.

`scribe capture` **redacts by default** — `password`, `token`, `secret`,
`api_key`, card and SSN fields are replaced before anything is written. Headers
are never recorded, and HAR files are written `0600`.

---

## Limitations

- Requires source access, so it cannot document a third-party API you don't own.
- Enrichment prompts have been stub-tested but not yet tuned against a real
  small model; expect rough edges on first use.
- cgo means cross-compilation needs a C toolchain.
- Express and Flask handlers are untyped, so their inferred schemas are
  low-confidence by design. Feed them traffic.

## Status

Roadmap v0.1 through v1.0 implemented. Not yet tagged or published to a module
proxy.

## License

MIT — see [LICENSE](LICENSE).
