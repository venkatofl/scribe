# Project Scribe: Your API, Documented by Reality

> **One-liner:** Scribe reads your codebase, your docs, and your real traffic, then produces a reviewable OpenAPI spec — and keeps it honest as your code changes. SDKs, mocks, and docs fall out for free.

## Vision
Scribe is an open-source, privacy-first engine that derives a **trustworthy API specification** from the sources that actually tell the truth: source code, existing documentation, and observed traffic.

It does not invent your API. It **reconciles** what your code does, what your docs claim, and what your users actually send — then surfaces the disagreements instead of guessing.

Once the spec exists, everything downstream (SDKs in 50 languages, mock servers, contract tests, docs sites, MCP tools) is a solved, deterministic problem handled by mature existing generators.

## The Problem: Spec Rot
Every API team hits the same wall:
1. **Nobody writes the spec.** Hand-authoring OpenAPI is a chore, so it never happens.
2. **When it exists, it rots.** The spec is written once, the code changes weekly, and drift is invisible until a customer's integration breaks.
3. **Docs lie quietly.** Prose describes an endpoint that was renamed six months ago, or omits the `pending` status that production has been returning all along.
4. **Everything downstream inherits the rot.** Stale spec means stale SDKs, stale mocks, stale docs.

**The valuable artifact is not the SDK. It's a spec that stays true.** Scribe owns that artifact; everything else is a side effect.

---

## Design Principle: Ground Truth Over Generation
The central bet: an LLM asked to *invent* an API surface from prose will hallucinate. An LLM asked to *match prose to endpoints already extracted from an AST* will not.

So Scribe pushes as much work as possible into deterministic parsing, and gives the model the narrowest possible job. This is what makes local, small models genuinely viable — and it dissolves the usual tension between privacy and quality.

---

## Architecture: The Reconciliation Pipeline

### Stage 0 — Extract (deterministic, no LLM)
Parse the codebase with real parsers. Route decorators, controller signatures, handler registrations, ORM models, type annotations, response DTOs, validation schemas.

*   **Targets:** FastAPI, Express, NestJS, Spring, Rails, Go (chi/gin/echo).
*   **Output:** Paths, methods, parameters, and types — exact, fast, and free.
*   **Why first:** This establishes the endpoint inventory. Nothing later is allowed to add endpoints that don't exist here without flagging it.

### Stage 1 — Enrich (LLM, narrow scope)
The AST gives structure but not meaning. Feed in Markdown, Notion exports, docstrings, code comments, and Postman collections; the model attaches **descriptions, examples, auth semantics, error cases, and deprecation notes** to endpoints that are already known.

*   **The model never discovers endpoints.** It only annotates them.
*   Runs against local Ollama by default (`http://localhost:11434`).

### Stage 2 — Observe (optional; the differentiator)
Point Scribe at real traffic — an HTTP proxy, HAR files, staging logs, or recordings from your own test suite.

Real request/response pairs resolve what static analysis fundamentally cannot:
*   Actual enum values in circulation
*   Fields that are nullable *in practice* despite the type
*   Real pagination and envelope shapes
*   Real error bodies, including the undocumented ones

**No competitor fuses AST + docs + live traffic.** This is the moat.

### Stage 3 — Reconcile
Three sources, one spec. Agreement raises confidence. Disagreement becomes a **finding**, never a silent guess:

| Finding | Meaning |
| :--- | :--- |
| Documented, not in code | Dead documentation |
| In code, undocumented | Shadow endpoint |
| Docs say `active\|inactive`, traffic shows `pending` | Schema drift |
| In code, never called in traffic | Candidate for deprecation |

Every field carries **provenance** (which source it came from) and a **confidence score**. Nothing is fabricated.

### Stage 4 — Review
A local web UI: endpoint list, confidence badges, citations back to the source line, side-by-side conflict resolution. Accept, edit, or reject.

Human corrections persist in a **`scribe.lock`** overrides file, so re-runs never clobber human judgment.

### Stage 5 — Emit
OpenAPI 3.1 out. Then plug into the existing ecosystem rather than rebuilding it:

*   **SDKs** → `openapi-generator` (50+ languages, maintained by others)
*   **Mocks** → Prism
*   **Fuzzing / contract tests** → Schemathesis
*   **Docs** → Scalar / Redoc
*   **Agent access** → generated MCP server

Zero codegen templates to write or maintain.

---

## The Wedge: `scribe diff`
Run it in CI. Fail the build when code and spec disagree.

```
$ scribe diff
✗ POST /orders — request field `currency` is now required (breaking)
✗ GET  /internal/metrics — new endpoint, undocumented
⚠ GET  /users — response `status` returned "pending" in traffic, not in schema
```

This is not a generator, it's a **guardrail** — and guardrails get budget. It also creates recurring usage that a one-shot generator never has: you run a generator once; you run a linter on every commit.

---

## Local-First (Ollama)
*   **Local connection:** `http://localhost:11434`, no data leaves the machine.
*   **Model-agnostic:** the LLM's job is summarization and matching, not architecture — so a 7B local model is genuinely sufficient.
*   **Cloud is an upgrade, not a requirement.** Larger models improve enrichment quality on messy docs; they are never load-bearing for correctness.

---

## Business Model: Open Core

| Feature | **Community (Free / Local)** | **Cloud (Paid)** |
| :--- | :--- | :--- |
| AST extraction | ✅ | ✅ |
| Doc enrichment (Ollama) | ✅ | ✅ + hosted models |
| Review UI + `scribe.lock` | ✅ | ✅ |
| `scribe diff` | Local CLI | PR bot + branch protection |
| Traffic capture & fusion | — | ✅ |
| Spec version history / breaking-change audit | — | ✅ |
| Multi-repo service catalog | — | ✅ |
| Hosted docs, mocks, SDK auto-publish | — | ✅ |
| Compliance | User-managed | SOC 2 |

---

## Competitive Landscape

| | Speakeasy / Fern | Doc-to-SDK AI tools | **Scribe** |
| :--- | :--- | :--- | :--- |
| **Input required** | Hand-written OpenAPI spec | Prose only | **Code + docs + traffic** |
| **LLM role** | None | Invents everything | **Matches & describes** |
| **Failure mode** | Spec rots silently | Hallucinated SDK that compiles and lies | **Flagged low-confidence finding** |
| **Output** | SDKs | One SDK | **Spec → whole ecosystem** |
| **Drift detection** | ❌ | ❌ | **✅ `scribe diff` in CI** |
| **Privacy** | Cloud | Cloud | **Local-first** |

---

## Roadmap
- [ ] **v0.1 — Extract.** `scribe scan` on FastAPI + Express → OpenAPI 3.1 with confidence scores. Pure AST, no LLM. Useful standalone; proves the core.
- [ ] **v0.2 — Enrich.** Doc ingestion via Ollama, plus the review UI and `scribe.lock`.
- [ ] **v0.3 — Guard.** `scribe diff` and a GitHub Action. This is the growth loop.
- [ ] **v0.4 — Observe.** Traffic capture (proxy + HAR ingest) and reconciliation findings.
- [ ] **v1.0 — Emit.** SDK / mock / docs / MCP emitters wrapping existing generators.

---

## Known Trade-off
Scribe requires code access, so it cannot document a third-party API you don't own — we give up the "just point it at a PDF" demo. That is a real market, but it's also the one where output is least verifiable and least trustworthy. Correctness wins.
