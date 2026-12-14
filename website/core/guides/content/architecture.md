# Architecture

GoVex splits responsibilities cleanly between **compile-time code generation** (Vex), **minimal browser transport** (a ~3 KB JS client + WebSocket server), and **pure Go runtime reconciliation**.

---

## Execution Pipeline

```text
  [1. Compile / Dev]
  core/*.gox  ──(Vex)──▶  .gox/gen/<mod>/*_gox.go  (+ generated .gox/main.go)
                                │
                           (go build)
                                ▼
                    Native binary (.gox/dev-server or dist/<app>)

  [2. Runtime]
  +-------------------------------------------------------------------+
  | Go HTTP / WebSocket Server            Browser (~3 KB client.js)   |
  |                                                                   |
  | 1. GET /                              <── Initial page request    |
  |    NewApp(ctx) -> Render()            ──▶ SSR HTML + CSS styles   |
  |                                                                   |
  | 2. Upgrade /_gox/ws                   <═> Live WebSocket session  |
  |    (holds per-tab state in RAM)                                   |
  |                                                                   |
  | 3. Event {type:"event", id, binds}    <── Click / Submit / Input  |
  |    -> Executes Go handler                                         |
  |    -> Re-renders HTML + dynamic CSS   ──▶ Head CSS + DOM morphing |
  |                                                                   |
  | 4. EvalJS[T] waits on @js[T](...)     ──▶ Executes JS expression  |
  |    (goroutine resumes on result)      <── {type:"js_result"}      |
  +-------------------------------------------------------------------+
```

---

## Package Map

| Package | Responsibility |
| --- | --- |
| `cmd/govex` | CLI entrypoint (`dev`, `build`, `lsp`, `parse`, `compile`). |
| `internal/parser` | Lexer/parser for `.gox` files (`mod`, `from`, `import`, `component`, `state`, `derived`, HTML/JSX, `@go`, `@js`, `@style`). |
| `internal/modfile` | Parser and validator for `_mod.gox` / `_mods.gox` alias manifests (`E010`–`E021`, `W022`). |
| `internal/vex` | `.gox` -> `.go` transpiler, import & cycle validation (`E001`–`E032`), sibling component resolution, and event/HTML emission. |
| `internal/diag` | Canonical structured diagnostics (`file:line:col Code message + hints`) and Levenshtein suggestions. |
| `internal/vex/clientjs` | Generated Go -> JavaScript for components that can run in the browser, and the Go-exact helpers they call. |
| `internal/cli` | Incremental builder, `.gox/_sdk` extractor, reverse-proxy hot-reload dev server (`govex dev`), and error overlay HTML. |
| `internal/lsp` | GoVex Language Server over stdio + line-preserving shadow `.go` translator + `gopls` proxy. |
| `pkg/runtime` | Per-session `Context`, child reconciliation (`MountChild`, `PropsSig`, pruning), HTML escaping, and dynamic style registry. |
| `pkg/server` | HTTP SSR handler, pure Go RFC 6455 WebSocket engine (`ws.go`) with optional RFC 7692 `permessage-deflate` (`ws_deflate.go`), live patching, and embedded `client.js` DOM morphing. |
| `pkg/styles` | Typed Flutter-inspired `Style` struct, deterministic responsive CSS compiler (`CompileClass`), and layout helpers. |
| `pkg/embed.go` | `//go:embed` archive of `pkg/runtime`, `pkg/server`, and `pkg/styles` so standalone `govex` binaries require no external repo checkout. |

---

## One Goroutine per Session

Each open tab has one session worker. It runs that tab's event handlers, input binders, `ctx.Update` callbacks and renders, one at a time, so component state needs no locks. A write to a shared flow only asks the other tabs' workers to render. It never renders them itself, so a slow tab cannot hold up the writer.

A panic in any of these is logged with its stack and stays inside the session. The browser keeps the last page that rendered, and other visitors are not affected. A panic in a goroutine you start yourself still ends the process, as in any Go program.

---

## Patches

The server keeps the last HTML it sent to each tab. After a render it compares the two versions and sends only the part between the first and the last difference, with the lengths of the old page to keep on either side:

```json
{"type":"patch","gen":8,"keep":[10412,8120],"html":"27"}
```

Lengths are in UTF-16 code units, which is how JavaScript counts. `client.js` rebuilds the page from this and morphs the DOM as before. If nothing changed, the server sends only an `ack`.

`gen` numbers each version of the page. The browser sends it back with every event, so a click made on an older version cannot reach a different button that now has the same event ID.

The browser asks for partial patches with `?partial=1` when it connects. A tab that was open before an upgrade still runs the old script, does not ask, and receives whole pages.

---

## Child Reconciliation

During each render pass in `wsSession.pushPatch` and `handleIndex`:

1. `ctx.BeginRender()` resets child `seen` flags and clears per-render compiled CSS rules.
2. Each mounted child component calls `ctx.MountChild(key, propsSig, factory)`:
   - Reuses the existing instance (preserving local `state`) when `key` and `propsSig` match.
   - Re-initializes the child instance when props change.
3. `ctx.EndRender()` prunes any child instances that were no longer rendered.

---

## Components in the Browser

`govex build --client-js` translates components to JavaScript that returns the same HTML, writes it to `.gox/client.js`, and lists every component with the first reason it has to stay on the server. Nothing loads the script yet: that is the next step of [RFC #87](https://github.com/newoxanamerym/GoVex/discussions/87).

```text
3 of 24 components can run in the browser
✓ demos.SplitBill
· demos.PackageSearch  calls play.SearchPackages (and 1 more)
· demos.Stage          has a child component
```

The translator (`internal/vex/clientjs`) reads the Go that Vex generated, with types from `go/types`. A component is translated as a whole or not at all:

- **Translated:** `string`, `int`, `int64`, `float64`, `bool`, slices and structs of those, local functions, `if`, `switch`, `for`, and the parts of `strings`, `strconv`, `math`, `slices` and `fmt` listed in `translate.go`.
- **Stays on the server:** child components, `@js`, goroutines, maps, pointers, calls to your own packages, package variables, and styles that depend on state.
- **Checked while it runs:** a number past `2^53`, a bad index or a division by zero throws a `RangeError`, so the caller can hand the component back to the server.

Slices need extra care, because two Go slices can share memory and JavaScript arrays cannot. Code where that would show, such as changing a list while another variable holds it, is refused (`slices.go`).

The tests send the same random events to the Go component and to the JavaScript and compare HTML and CSS after each one. They need Node, and are skipped where it is not installed. GoVex itself does not use Node. On arm64 servers Go may round `x*y + z` once instead of twice, so the last digit of such a `float64` can differ from the browser.

## HTTP Middleware & Custom Handlers

`server.App` exposes standard Go HTTP extension hooks while keeping SSR, static asset serving, and `/_gox/ws` WebSocket upgrades on the same server:

- `App.Use(mw ...func(http.Handler) http.Handler)` wraps the underlying `http.ServeMux` in registration order (first registered runs outermost) across SSR, static, WebSocket, and custom routes.
- `upgradeWebSocket` uses `http.NewResponseController(w).Hijack()`, so middleware that wraps `http.ResponseWriter` while implementing `Unwrap() http.ResponseWriter` preserves WebSocket hijacking on `/_gox/ws`.
- `App.Handle(pattern, handler)` and `App.HandleFunc(pattern, fn)` register custom endpoints on the underlying `http.ServeMux` alongside GoVex routes (`/` catch-all, `/_gox/client.js`, `/_gox/ws`).
- `/_gox/ws` rejects cross-origin upgrades with 403 by default. `App.AllowedOrigins` replaces that same-origin default with a strict allowlist (scheme and host, case-insensitive); `App.CheckOrigin` remains an explicit hook that takes precedence, and both can be combined.
- `App.MaxEventRate`, `App.EventBurst`, and `App.MaxMessageBytes` bound incoming WebSocket messages per connection; excess traffic closes the connection with status 1008 (rate limit) or 1009 (oversized frame). Defaults are 500 events/s, burst 1000, and 256 KiB; setting `MaxEventRate` to 0 or less disables rate limiting.
- `App.WSCompression` (off by default) accepts RFC 7692 `permessage-deflate` on `/_gox/ws` when the browser offers it, using `compress/flate` with `server_no_context_takeover` and `client_no_context_takeover`, so each message is compressed on its own and no compression state is kept between messages. Outgoing patches are sent compressed when that makes them smaller. A compressed incoming message that inflates past `MaxMessageBytes` closes the connection with 1009, and a compressed frame on a connection that did not negotiate the extension closes it with 1002. Compressing pages that mix secrets with text an attacker can influence can leak those secrets through message sizes (as in CRIME/BREACH), so leave it off for such pages.
- `App.ListenAndServe(addr)` shuts down gracefully on `SIGINT`/`SIGTERM`. `App.Shutdown(ctx)` stops accepting connections, drains in-flight requests, sends active WebSocket sessions a `1001 Going Away` close frame, and returns when connections drain or `ctx` expires. `App.ListenAndServeContext(ctx, addr, timeout)` accepts a caller-supplied shutdown trigger and bounded timeout. Generated server binaries wire `signal.NotifyContext` for `SIGINT`/`SIGTERM` with a 10s shutdown bound.

---

## Embedded SDK

Standalone `govex` binaries embed the runtime, server, and styles packages via `pkg/embed.go`. When building a user project outside the GoVex source repository, `internal/cli/builder.go` extracts those sources into `.gox/_sdk/` and wires `.gox/go.mod` with:

```go
replace github.com/newoxanamerym/GoVex => ./_sdk
```

User projects that also contain a root `go.mod` automatically have their module path, `require` directives, and `go.sum` merged into `.gox/go.mod`. The extracted SDK declares Go 1.22. The generated workspace uses that minimum unless the project's root `go.mod` asks for a newer version.

---

## Language Server (`internal/lsp`)

To give editors full Go type checking, hover docs, completion, and go-to-definition inside `.gox` files:

1. `shadow.go` translates each `.gox` buffer into a **1:1 line-preserving** shadow `.go` file (`colDeltas` maps column shifts where `mod` becomes `package` or `state`/`derived` become `:=`).
2. `internal/lsp/server.go` handles GoX-native features (`from` completion scoped to `_mod.gox`, `.css` completions, component/CSS go-to-definition, and Vex/modfile diagnostics) and proxies Go expressions/imports to a managed `gopls` subprocess.
