// Replays the sessions recorded by driver.go and compares every render.
const results = {};
for (const line of require("fs").readFileSync(process.argv[2], "utf8").split("\n")) {
  if (!line) continue;
  const { name, styles, steps } = JSON.parse(line);
  const r = (results[name] ??= { Name: name, Sessions: 0, Steps: 0, Refused: 0, Bad: 0, Diff: "" });
  r.Sessions++;
  let handlers, binders, rules, next = 0;
  const ctx = {
    NextEventID: () => "evt_" + ++next,
    RegisterHandler: (id, fn) => { handlers[id] = fn; },
    RegisterBinder: (key, fn) => { binders[key] = fn; },
    RegisterStyle: (key, css) => { if (key && css && !rules.has(key)) rules.set(key, css); },
    BindKey: (key) => key,
  };
  const comp = goxComponents[name]($rt, styles, ctx);
  for (const [i, s] of steps.entries()) {
    let html = "", error = null;
    try {
      $rt.start();
      if (s.event) handlers[s.event]?.(s.value === null ? [] : [s.value]);
      else if (s.bind) binders[s.bind]?.(s.value);
      handlers = {}; binders = {}; rules = new Map(); next = 0;
      const w = { s: "" };
      comp.render(w);
      html = w.s;
    } catch (e) {
      if (!(e instanceof RangeError)) throw e;
      error = e.message;
    }
    if (error) { // Refusing is always safe, and has to happen when Go panics.
      if (!s.panic) r.Refused++;
      break;
    }
    const css = [...rules.values()].join("");
    if (s.panic || html !== s.html || css !== s.css) {
      if (!r.Bad++) {
        let at = 0;
        while (at < html.length && html[at] === s.html[at]) at++;
        r.Diff = JSON.stringify({ step: i, event: s.event, bind: s.bind, value: s.value, goPanics: !!s.panic, sameCSS: css === s.css, go: s.html.slice(Math.max(0, at - 60), at + 60), js: html.slice(Math.max(0, at - 60), at + 60) }, null, 1);
      }
      break;
    }
    r.Steps++;
  }
}
console.log(JSON.stringify(Object.values(results)));
