// GoX Micro-Runtime (~3 KB) — WebSocket bridge, buffered bind, @js exec/eval & DOM morphing
(() => {
  const root = document.getElementById("gox-root");
  if (!root) return;

  const isDev = root.getAttribute("data-gox-dev") === "1";
  const transitionMode = root.getAttribute("data-gox-transitions") || "none";
  const transitionsEnabled = transitionMode === "fade" || transitionMode === "slide";
  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  let ws = null;
  let retryDelay = 150;
  let hasConnectedOnce = false;
  let activeTransition = null;

  // Mirrors the WebSocket lifecycle on #gox-root as data-gox-state, so apps can show an
  // offline or reconnecting banner in pure CSS, and announces each change on window.
  function setState(state) {
    if (root.dataset.goxState === state) return;
    root.dataset.goxState = state;
    window.dispatchEvent(new CustomEvent("gox:connection", { detail: { state } }));
  }

  function connect() {
    const isReconnect = hasConnectedOnce;
    setState(isReconnect ? "reconnecting" : "connecting");
    const loc = encodeURIComponent(location.pathname + location.search);
    const wsPath = isReconnect && !isDev ? `/_gox/ws?path=${loc}&recover=1` : `/_gox/ws?path=${loc}`;
    ws = new WebSocket(`${proto}//${location.host}${wsPath}`);

    ws.onopen = () => {
      retryDelay = 150;
      if (isReconnect) {
        if (isDev) {
          // Dev server restarted (e.g. govex dev binary swap) — reload cleanly for fresh CSS + state
          location.reload();
          return;
        }
        // Production reconnect: preserve half-filled DOM inputs in memory without browser storage or page reload
        send({ type: "recover", binds: collectBinds(root) });
      }
      hasConnectedOnce = true;
      setState("connected");
    };

    ws.onmessage = async (ev) => {
      let msg;
      try {
        msg = JSON.parse(ev.data);
      } catch {
        return;
      }

      if (msg.type === "patch") {
        const applyPatch = () => {
          if (typeof msg.title === "string" && msg.title !== "" && document.title !== msg.title) {
            document.title = msg.title;
          }
          if (typeof msg.url === "string" && msg.url !== "") {
            const cur = location.pathname + location.search;
            if (msg.replace) {
              history.replaceState(null, "", msg.url);
            } else if (cur !== msg.url) {
              history.pushState(null, "", msg.url);
            }
          }
          if (typeof msg.css === "string") {
            let styleEl = document.getElementById("gox-dynamic-styles");
            if (!styleEl) {
              styleEl = document.createElement("style");
              styleEl.id = "gox-dynamic-styles";
              document.head.appendChild(styleEl);
            }
            if (styleEl.textContent !== msg.css) {
              styleEl.textContent = msg.css;
            }
          }
          const target = msg.target
            ? root.querySelector(`[data-gox-id="${CSS.escape(msg.target)}"]`) || root
            : root;
          morphRoot(target, msg.html);
        };

        const reduceMotion =
          typeof window.matchMedia === "function" &&
          window.matchMedia("(prefers-reduced-motion: reduce)").matches;

        if (msg.nav && transitionsEnabled && !reduceMotion) {
          if (typeof document.startViewTransition === "function") {
            if (activeTransition) {
              try {
                activeTransition.skipTransition();
              } catch {}
            }
            const vt = document.startViewTransition(applyPatch);
            activeTransition = vt;
            if (vt && vt.finished && typeof vt.finished.finally === "function") {
              vt.finished.finally(() => {
                if (activeTransition === vt) {
                  activeTransition = null;
                }
              });
            }
          } else {
            applyPatch();
            if (typeof root.animate === "function") {
              const frames =
                transitionMode === "slide"
                  ? [
                      { opacity: 0.72, transform: "translateX(12px)" },
                      { opacity: 1, transform: "translateX(0)" },
                    ]
                  : [{ opacity: 0.72 }, { opacity: 1 }];
              root.animate(frames, {
                duration: 180,
                easing: "cubic-bezier(0.22, 1, 0.36, 1)",
              });
            }
          }
        } else {
          applyPatch();
        }
      } else if (msg.type === "js_exec") {
        runJS(msg.code, msg.vars || {}, false);
      } else if (msg.type === "js_eval") {
        try {
          const val = await runJS(msg.code, msg.vars || {}, true);
          send({ type: "js_result", id: msg.id, value: val ?? null });
        } catch (err) {
          send({ type: "js_result", id: msg.id, error: String(err) });
        }
      }
    };

    ws.onclose = async () => {
      if (isDev) {
        // In `govex dev`, if the rebuild failed, reload immediately to show the Error Overlay
        try {
          const res = await fetch("/_gox/dev-status", { cache: "no-store" });
          if (res.ok) {
            const data = await res.json();
            if (data && data.ok === false && data.error) {
              location.reload();
              return;
            }
          }
        } catch {}
      }
      if (hasConnectedOnce) setState("reconnecting");
      // Equal jitter: wait between half and all of the backoff, so clients dropped by one
      // server restart do not all reconnect in the same instant. The 4000 ms cap still holds.
      setTimeout(connect, retryDelay / 2 + Math.random() * (retryDelay / 2));
      retryDelay = Math.min(retryDelay * 1.5, 4000);
    };
  }

  function send(payload) {
    if (ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify(payload));
    }
  }

  // Safely evaluates @js(...) by replacing $var references with __v["var"] lookups
  function runJS(code, vars, wantReturn) {
    const transformed = code.replace(
      /\$([a-zA-Z_][a-zA-Z0-9_]*(?:\.[a-zA-Z_][a-zA-Z0-9_]*)*(?:\(\))?)/g,
      (_, name) => `__v[${JSON.stringify(name)}]`
    );
    const body = wantReturn ? `return (${transformed});` : `${transformed};`;
    const fn = new Function("__v", body);
    return fn(vars);
  }

  // Collect all buffered [data-gox-bind] values
  function collectBinds(scope) {
    const binds = {};
    scope.querySelectorAll("[data-gox-bind]").forEach((el) => {
      const key = el.getAttribute("data-gox-bind");
      if (!key) return;
      binds[key] = el.type === "checkbox" ? String(el.checked) : el.value;
    });
    return binds;
  }

  // Delegated click handler (client-only @js, SPA links, and server events)
  root.addEventListener("click", (e) => {
    const jsTarget = e.target.closest("[data-gox-js-click]");
    if (jsTarget && root.contains(jsTarget)) {
      runJS(jsTarget.getAttribute("data-gox-js-click"), {}, false);
    }

    const link = e.target.closest("a[data-gox-link]");
    if (link && root.contains(link)) {
      if (!e.defaultPrevented && e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey) {
        e.preventDefault();
        const href = link.getAttribute("href") || "/";
        const replace = link.getAttribute("data-gox-replace") === "1";
        const cur = location.pathname + location.search;
        if (replace) {
          history.replaceState(null, "", href);
        } else if (cur !== href) {
          history.pushState(null, "", href);
        }
        send({ type: "navigate", path: href });
        return;
      }
    }

    const srvTarget = e.target.closest("[data-gox-on-click]");
    if (srvTarget && root.contains(srvTarget)) {
      const id = srvTarget.getAttribute("data-gox-on-click");
      send({ type: "event", id, binds: collectBinds(root) });
    }
  });

  window.addEventListener("popstate", () => {
    send({ type: "navigate", path: location.pathname + location.search });
  });

  // Delegated form submit handler
  root.addEventListener("submit", (e) => {
    const form = e.target.closest("[data-gox-on-submit]");
    if (!form || !root.contains(form)) return;
    e.preventDefault();
    const id = form.getAttribute("data-gox-on-submit");
    send({ type: "event", id, binds: collectBinds(root) });
  });

  // Lightweight DOM morphing (preserves focus & unchanged nodes)
  function morphRoot(container, html) {
    const tpl = document.createElement("template");
    tpl.innerHTML = html.trim();
    morphChildren(container, tpl.content);
  }

  function morphChildren(fromParent, toParent) {
    const fromNodes = Array.from(fromParent.childNodes);
    const toNodes = Array.from(toParent.childNodes);
    const max = Math.max(fromNodes.length, toNodes.length);

    for (let i = 0; i < max; i++) {
      const cur = fromNodes[i];
      const next = toNodes[i];

      if (!cur && next) {
        fromParent.appendChild(next.cloneNode(true));
      } else if (cur && !next) {
        fromParent.removeChild(cur);
      } else if (cur && next) {
        morphNode(cur, next);
      }
    }
  }

  function morphNode(cur, next) {
    if (cur.nodeType !== next.nodeType || cur.nodeName !== next.nodeName) {
      cur.parentNode.replaceChild(next.cloneNode(true), cur);
      return;
    }

    if (cur.nodeType === Node.TEXT_NODE) {
      if (cur.textContent !== next.textContent) {
        cur.textContent = next.textContent;
      }
      return;
    }

    if (cur.nodeType === Node.ELEMENT_NODE) {
      // Sync attributes
      for (const attr of Array.from(next.attributes)) {
        if (cur.getAttribute(attr.name) !== attr.value) {
          cur.setAttribute(attr.name, attr.value);
        }
      }
      for (const attr of Array.from(cur.attributes)) {
        if (!next.hasAttribute(attr.name)) {
          cur.removeAttribute(attr.name);
        }
      }

      // Keep form input values synced with server state
      if (cur.tagName === "INPUT" || cur.tagName === "TEXTAREA") {
        const nextVal = next.getAttribute("value") ?? "";
        if (cur.value !== nextVal) {
          cur.value = nextVal;
        }
      }

      morphChildren(cur, next);
    }
  }

  connect();
})();
