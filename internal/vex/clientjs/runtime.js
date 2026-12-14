// Go's behaviour for translated components. Every function here returns exactly what Go
// returns, or throws. The caller then hands the component back to the server.
const $rt = (() => {
  const refuse = (why) => {
    throw new RangeError("gox: " + why);
  };

  let ticks = 0;

  // ---- Numbers ----

  const int = (n) => (Number.isSafeInteger(n) ? n + 0 : refuse("number past 2^53")); // + 0 turns -0 into 0
  const trunc = (n) => int(Math.trunc(n));
  const div = (a, b) => (b === 0 ? refuse("integer divide by zero") : Math.trunc(a / b) + 0);
  const mod = (a, b) => (b === 0 ? refuse("integer divide by zero") : (a % b) + 0);

  const special = (n) => (Number.isNaN(n) ? "NaN" : n === Infinity ? "+Inf" : n === -Infinity ? "-Inf" : null);
  const sign = (n) => (n < 0 || Object.is(n, -0) ? "-" : "");

  // What fmt.Sprint prints: the shortest digits, with an exponent from 1e+06 up and below 1e-4.
  const float = (n) => {
    const s = special(n);
    if (s) return s;
    const a = Math.abs(n);
    if (a === 0 || (a >= 1e-4 && a < 1e6)) return sign(n) + String(a);
    const [digits, exp] = a.toExponential().split("e");
    return sign(n) + digits + "e" + exp[0] + exp.slice(1).padStart(2, "0");
  };

  // fmt's %.2f. JavaScript rounds an exact half up and Go rounds it to the even digit.
  const fixed = (n, places) => {
    const s = special(n);
    if (s) return s;
    const a = Math.abs(n);
    if (a >= 1e21) refuse("number too large for toFixed");
    let out = a.toFixed(places);
    const full = a.toFixed(100);
    const dot = full.indexOf(".");
    const rest = full.slice(dot + 1 + places);
    if (rest[0] === "5" && !/[1-9]/.test(rest.slice(1))) {
      const down = places ? full.slice(0, dot + 1 + places) : full.slice(0, dot);
      if ("02468".includes(down[down.length - 1])) out = down;
    }
    return sign(n) + out;
  };

  const pad = (n, width) => {
    const s = String(Math.abs(n));
    return n < 0 ? "-" + s.padStart(width - 1, "0") : s.padStart(width, "0");
  };

  // ---- Lists ----

  const at = (a, i) => (i >= 0 && i < a.length ? a[i] : refuse("index out of range"));
  const put = (a, i, v) => {
    if (!(i >= 0 && i < a.length)) refuse("index out of range");
    a[i] = v;
  };
  // Go also allows a high bound past the length, up to the capacity, which is not known here.
  const slice = (a, lo, hi = a.length) => (lo >= 0 && lo <= hi && hi <= a.length ? a.slice(lo, hi) : refuse("slice bounds out of range"));

  // ---- Text ----

  const entities = { "&": "&amp;", "'": "&#39;", "<": "&lt;", ">": "&gt;", '"': "&#34;" };
  const escape = (s) => s.replace(/[&'<>"]/g, (c) => entities[c]);
  const encoder = new TextEncoder();
  const bytes = (s) => encoder.encode(s).length;

  // unicode.IsSpace. JavaScript's own list has U+FEFF and not U+0085.
  const space = "[\\t-\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000]+";
  const trimRe = new RegExp(`^${space}|${space}$`, "g");
  const spaceRe = new RegExp(space);

  // Go changes case one character at a time and never turns one character into two.
  const ascii = /^[\x00-\x7f]*$/;
  // Letters that have a second case in Unicode 15, which Go 1.21 to 1.26 uses. Browsers
  // learn new letters sooner, so changing the case of any other letter is refused.
  const cased = new RegExp(
    "^[" +
      "\\u00b5-\\u0377\\u037b-\\u037f\\u0386-\\u038a\\u038c\\u038e-\\u03a1\\u03a3-\\u052f\\u0531-\\u0556\\u0561-\\u0586\\u10a0-\\u10c5\\u10c7" +
      "\\u10cd\\u10d0-\\u10ff\\u13a0-\\u13f5\\u13f8-\\u13fd\\u1c80-\\u1c88\\u1c90-\\u1cba\\u1cbd-\\u1cbf\\u1d79-\\u1f15\\u1f18-\\u1f1d" +
      "\\u1f20-\\u1f45\\u1f48-\\u1f4d\\u1f51-\\u1f57\\u1f59\\u1f5b\\u1f5d\\u1f5f-\\u1f7d\\u1f80-\\u1fb3\\u1fb8-\\u1fc3\\u1fc8-\\u1fd1" +
      "\\u1fd8-\\u1fdb\\u1fe0-\\u1fec\\u1ff3\\u1ff8-\\u1ffc\\u2126-\\u2184\\u24b6-\\u24e9\\u2c00-\\u2cf3\\u2d00-\\u2d25\\u2d27\\u2d2d" +
      "\\ua640-\\ua69b\\ua722-\\ua7ca\\ua7d0-\\ua7d1\\ua7d6-\\ua7d9\\ua7f5-\\ua7f6\\uab53\\uab70-\\uabbf\\uff21-\\uff5a\\u{10400}-\\u{1044f}" +
      "\\u{104b0}-\\u{104d3}\\u{104d8}-\\u{104fb}\\u{10570}-\\u{1057a}\\u{1057c}-\\u{1058a}\\u{1058c}-\\u{10592}\\u{10594}-\\u{10595}" +
      "\\u{10597}-\\u{105a1}\\u{105a3}-\\u{105b1}\\u{105b3}-\\u{105b9}\\u{105bb}-\\u{105bc}\\u{10c80}-\\u{10cb2}\\u{10cc0}-\\u{10cf2}" +
      "\\u{118a0}-\\u{118df}\\u{16e40}-\\u{16e7f}\\u{1e900}-\\u{1e943}" +
      "]$",
    "u"
  );
  const mapCase = (s, change, exceptions) => {
    if (ascii.test(s)) return change(s);
    let out = "";
    for (const c of s) {
      const m = change(c);
      if (m === c || ascii.test(c)) out += m;
      else if (c in exceptions) out += exceptions[c];
      else if ([...m].length !== 1) out += c;
      else if (cased.test(c) && (cased.test(m) || ascii.test(m))) out += m;
      else refuse("letter too new for Go");
    }
    return out;
  };
  const lowerExceptions = { "İ": "i" };
  const upperExceptions = {};
  for (const [from, to, n] of [[0x1f80, 0x1f88, 8], [0x1f90, 0x1f98, 8], [0x1fa0, 0x1fa8, 8], [0x1fb3, 0x1fbc, 1], [0x1fc3, 0x1fcc, 1], [0x1ff3, 0x1ffc, 1]]) {
    for (let i = 0; i < n; i++) upperExceptions[String.fromCodePoint(from + i)] = String.fromCodePoint(to + i);
  }

  const strings = {
    Contains: (s, sub) => s.includes(sub),
    HasPrefix: (s, p) => s.startsWith(p),
    HasSuffix: (s, p) => s.endsWith(p),
    Join: (a, sep) => a.join(sep),
    Repeat: (s, n) => (n < 0 || s.length * n > 1e7 ? refuse("bad repeat count") : s.repeat(n)),
    ReplaceAll: (s, old, to) => (old === "" ? to + [...s].map((c) => c + to).join("") : s.split(old).join(to)),
    Split: (s, sep) => (sep === "" ? [...s] : s.split(sep)),
    Fields: (s) => s.split(spaceRe).filter((f) => f !== ""),
    ToLower: (s) => mapCase(s, (c) => c.toLowerCase(), lowerExceptions),
    ToUpper: (s) => mapCase(s, (c) => c.toUpperCase(), upperExceptions),
    TrimPrefix: (s, p) => (s.startsWith(p) ? s.slice(p.length) : s),
    TrimSpace: (s) => s.replace(trimRe, ""),
    TrimSuffix: (s, p) => (s.endsWith(p) ? s.slice(0, s.length - p.length) : s),
  };

  // Errors are only ever compared with nil, so any value that is not null will do.
  const strconv = {
    Atoi: (s) => (/^[+-]?[0-9]+$/.test(s) ? [int(Number(s)), null] : [0, "syntax"]),
    FormatBool: String,
    Itoa: String,
    ParseFloat: (s) => {
      if (/^[+-]?([0-9]+\.?[0-9]*|\.[0-9]+)(e[+-]?[0-9]+)?$/i.test(s)) {
        const n = Number(s);
        return [n, Number.isFinite(n) ? null : "range"];
      }
      // Go also reads inf, nan, hexadecimal and underscores between digits.
      return /^[+-]?(inf|nan|0x)|[0-9]_[0-9]/i.test(s) ? refuse("unusual number " + s) : [0, "syntax"];
    },
  };

  const math = {
    Abs: Math.abs,
    Ceil: Math.ceil,
    Floor: Math.floor,
    IsInf: (n, s) => (s >= 0 && n === Infinity) || (s <= 0 && n === -Infinity),
    IsNaN: Number.isNaN,
    Max: (a, b) => (a === Infinity || b === Infinity ? Infinity : Math.max(a, b)), // Even with NaN, as in Go
    Min: (a, b) => (a === -Infinity || b === -Infinity ? -Infinity : Math.min(a, b)),
    Round: (n) => {
      const t = Math.trunc(n);
      return Math.abs(n - t) >= 0.5 ? t + Math.sign(n) : t;
    },
    Sqrt: Math.sqrt,
    Trunc: Math.trunc,
  };

  // ---- HTML ----

  const booleans = new Set(
    ("allowfullscreen async autofocus autoplay checked controls default defer disabled formnovalidate hidden inert ismap itemscope " +
      "loop multiple muted nomodule novalidate open playsinline readonly required reversed selected").split(" ")
  );
  const urls = new Set(["href", "src", "xlink:href", "action", "formaction", "poster", "data", "cite"]);

  const safeURL = (raw) => {
    const s = raw.replace(/[\x00-\x20\x7f]/g, "").replace(/[A-Z]/g, (c) => c.toLowerCase());
    const colon = s.indexOf(":");
    if (colon === -1) return raw;
    const slash = s.search(/[/?#]/);
    if (slash !== -1 && slash < colon) return raw;
    return /^(https?|mailto|tel):|^data:image\/(png|jpeg|jpg|gif|webp|avif)[;,]/.test(s) ? raw : "";
  };

  const safeSrcset = (raw) => {
    const kept = [];
    for (const part of raw.split(",")) {
      const candidate = strings.TrimSpace(part);
      if (candidate === "") continue;
      const gap = candidate.search(/[ \t\n\r]/);
      const url = safeURL(gap === -1 ? candidate : candidate.slice(0, gap));
      const size = gap === -1 ? "" : strings.TrimSpace(candidate.slice(gap));
      if (url !== "") kept.push(size === "" ? url : url + " " + size);
    }
    return kept.join(", ");
  };

  const attr = (w, name, value) => {
    const key = name.toLowerCase().trim();
    if (typeof value === "boolean") {
      if (booleans.has(key)) {
        if (value) w.s += ` ${name}=""`;
        return;
      }
      value = String(value);
    }
    w.s += ` ${name}="${escape(key === "srcset" ? safeSrcset(value) : urls.has(key) ? safeURL(value) : value)}"`;
  };

  // A style is {css: "color:red"} or, once compiled by the server, {class, rules, css}.
  const classAndStyle = (w, ctx, cls, style) => {
    cls = strings.TrimSpace(cls);
    if (style) {
      for (const [key, rule] of style.rules || []) ctx.RegisterStyle(key, rule);
      if (style.class) {
        attr(w, "class", cls ? cls + " " + style.class : style.class);
        return;
      }
    }
    if (cls) attr(w, "class", cls);
    if (style && style.css) attr(w, "style", style.css);
  };

  return {
    int, trunc, div, mod, float, fixed, pad,
    at, put, slice,
    escape, bytes, strings, strconv, math,
    slices: {
      Contains: (a, v) => a.indexOf(v) !== -1,
      Delete: (a, i, j) => (i >= 0 && i <= j && j <= a.length ? [...a.slice(0, i), ...a.slice(j)] : refuse("slice bounds out of range")),
    },
    ternary: (cond, a, b) => (cond ? a : b),
    assert: (v, type) => (typeof v === type ? [v, true] : [type === "string" ? "" : false, false]),
    css: (text) => ({ css: text }),
    attr, classAndStyle,
    // A loop that never ends would freeze the page. On the server it only costs one session.
    tick: () => (++ticks > 1e7 ? refuse("loop runs too long") : undefined),
    start: () => { ticks = 0; },
  };
})();
