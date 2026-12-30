const MAX_HIGHLIGHT_BYTES = 512 * 1024;
const MAX_HIGHLIGHT_LINES = 10_000;

const CODE_FORMATS = new Set([
  "java", "js", "mjs", "cjs", "ts", "tsx", "jsx",
  "css", "scss", "less", "html", "htm", "xml", "vue",
  "py", "php", "go", "sh", "bash",
  "c", "h", "cpp", "hpp", "cs", "rs", "rb", "kt", "swift",
  "sql", "json", "yaml", "yml", "ini", "conf", "properties", "toml",
]);

const KEYWORDS = {
  c: new Set([
    "abstract", "as", "async", "await", "bool", "boolean", "break", "byte", "case", "catch",
    "char", "class", "const", "continue", "default", "defer", "do", "double", "else", "enum",
    "export", "extends", "extern", "fallthrough", "false", "final", "finally", "float", "fn",
    "for", "from", "func", "function", "go", "goto", "if", "impl", "implements", "import", "in",
    "inline", "int", "interface", "internal", "is", "let", "long", "loop", "map", "match", "mod",
    "mut", "namespace", "new", "nil", "null", "override", "package", "private", "protected", "pub",
    "public", "range", "readonly", "ref", "return", "select", "self", "short", "signed", "sizeof",
    "static", "struct", "super", "switch", "template", "this", "throw", "throws", "trait", "true",
    "try", "type", "typedef", "typeof", "undefined", "unsigned", "use", "using", "val", "var",
    "virtual", "void", "volatile", "where", "while", "yield", "echo", "require", "include", "foreach",
  ]),
  py: new Set([
    "False", "None", "True", "and", "as", "assert", "async", "await", "break", "class",
    "continue", "def", "del", "elif", "else", "except", "finally", "for", "from", "global",
    "if", "import", "in", "is", "lambda", "nonlocal", "not", "or", "pass", "raise", "return",
    "try", "while", "with", "yield", "match", "case", "self",
  ]),
  sh: new Set([
    "if", "then", "else", "elif", "fi", "for", "in", "do", "done", "while", "until",
    "case", "esac", "function", "return", "local", "export", "readonly", "set", "unset",
    "shift", "exit", "exec", "source", "true", "false",
  ]),
  rb: new Set([
    "alias", "and", "begin", "break", "case", "class", "def", "do", "else", "elsif",
    "end", "ensure", "false", "for", "if", "in", "module", "next", "nil", "not", "or",
    "redo", "rescue", "retry", "return", "self", "super", "then", "true", "undef", "unless",
    "until", "when", "while", "yield", "require",
  ]),
  sql: new Set([
    "select", "from", "where", "join", "inner", "left", "right", "full", "outer", "on",
    "group", "by", "order", "having", "limit", "offset", "insert", "into", "values", "update",
    "set", "delete", "create", "alter", "drop", "table", "index", "view", "database", "as",
    "and", "or", "not", "null", "is", "in", "exists", "between", "like", "distinct", "union",
    "all", "case", "when", "then", "else", "end", "primary", "key", "foreign", "references",
    "constraint", "default", "unique", "asc", "desc", "true", "false", "begin", "commit", "rollback",
  ]),
};

export function isCodeFormat(format) {
  return CODE_FORMATS.has(format);
}

export function canHighlightCode(raw) {
  if (raw.length > MAX_HIGHLIGHT_BYTES) return false;
  let lines = 1;
  for (let i = 0; i < raw.length; i++) {
    if (raw.charCodeAt(i) === 10 && ++lines > MAX_HIGHLIGHT_LINES) return false;
  }
  return true;
}

function appendToken(parent, cls, text) {
  if (!text) return;
  if (!cls) {
    parent.append(document.createTextNode(text));
    return;
  }
  const span = document.createElement("span");
  span.className = cls;
  span.textContent = text;
  parent.append(span);
}

function tokenizeMarkup(text, out) {
  const re = /<!--[\s\S]*?-->|<\/?[A-Za-z_][\w:.-]*|\s+[A-Za-z_:][\w:.-]*(?=\s*=)|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|\/?>/g;
  let last = 0;
  for (const m of text.matchAll(re)) {
    if (m.index > last) appendToken(out, "", text.slice(last, m.index));
    const tok = m[0];
    if (tok.startsWith("<!--")) appendToken(out, "tok-com", tok);
    else if (tok.startsWith("<") || tok === ">" || tok === "/>") appendToken(out, "tok-tag", tok);
    else if (tok.startsWith('"') || tok.startsWith("'")) appendToken(out, "tok-str", tok);
    else appendToken(out, "tok-attr", tok);
    last = m.index + tok.length;
  }
  if (last < text.length) appendToken(out, "", text.slice(last));
}

function tokenizeCSS(text, out) {
  const re = /\/\*[\s\S]*?\*\/|\/\/[^\n]*|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|@[A-Za-z-]+|[A-Za-z-]+(?=\s*:)|#[0-9a-fA-F]{3,8}\b|\b\d+(?:\.\d+)?(?:px|rem|em|vh|vw|%|s|ms|deg)?\b/g;
  let last = 0;
  for (const m of text.matchAll(re)) {
    if (m.index > last) appendToken(out, "", text.slice(last, m.index));
    const tok = m[0];
    if (tok.startsWith("/*") || tok.startsWith("//")) appendToken(out, "tok-com", tok);
    else if (tok.startsWith('"') || tok.startsWith("'")) appendToken(out, "tok-str", tok);
    else if (tok.startsWith("@")) appendToken(out, "tok-kw", tok);
    else if (tok.startsWith("#") || /^\d/.test(tok)) appendToken(out, "tok-num", tok);
    else appendToken(out, "tok-key", tok);
    last = m.index + tok.length;
  }
  if (last < text.length) appendToken(out, "", text.slice(last));
}

function tokenizeJSON(text, out) {
  const re = /"(?:\\.|[^"\\])*"(?=\s*:)|"(?:\\.|[^"\\])*"|\b(?:true|false|null)\b|-?\b\d+(?:\.\d+)?(?:[eE][+-]?\d+)?\b/g;
  let last = 0;
  for (const m of text.matchAll(re)) {
    if (m.index > last) appendToken(out, "", text.slice(last, m.index));
    const tok = m[0];
    if (tok.startsWith('"')) {
      const next = text.slice(m.index + tok.length);
      appendToken(out, /^\s*:/.test(next) ? "tok-key" : "tok-str", tok);
    } else if (tok === "true" || tok === "false" || tok === "null") {
      appendToken(out, "tok-kw", tok);
    } else {
      appendToken(out, "tok-num", tok);
    }
    last = m.index + tok.length;
  }
  if (last < text.length) appendToken(out, "", text.slice(last));
}

function tokenizeConfig(text, out) {
  const lines = text.split("\n");
  lines.forEach((line, idx) => {
    const trimmed = line.trimStart();
    if (trimmed.startsWith("#") || trimmed.startsWith(";")) {
      appendToken(out, "tok-com", line);
    } else if (/^\[[^\]]+\]\s*$/.test(trimmed)) {
      appendToken(out, "tok-tag", line);
    } else {
      const m = /^(\s*-?\s*)([A-Za-z0-9_.-]+)(\s*[:=])(.*)$/.exec(line);
      if (m) {
        appendToken(out, "", m[1]);
        appendToken(out, "tok-key", m[2]);
        appendToken(out, "", m[3]);
        const val = m[4];
        const vTrim = val.trim();
        if (/^(?:"[^"]*"|'[^']*')$/.test(vTrim)) appendToken(out, "tok-str", val);
        else if (/^(?:true|false|null|yes|no|on|off)$/i.test(vTrim)) appendToken(out, "tok-kw", val);
        else if (/^-?\d+(?:\.\d+)?$/.test(vTrim)) appendToken(out, "tok-num", val);
        else appendToken(out, "", val);
      } else {
        appendToken(out, "", line);
      }
    }
    if (idx < lines.length - 1) appendToken(out, "", "\n");
  });
}

function tokenizeGeneral(text, format, out) {
  let kwSet = KEYWORDS.c;
  let caseInsensitive = false;
  let re;
  if (format === "sql") {
    kwSet = KEYWORDS.sql;
    caseInsensitive = true;
    re = /--[^\n]*|\/\*[\s\S]*?\*\/|'(?:''|[^'])*'|"(?:""|[^"])*"|\b\d+(?:\.\d+)?\b|\b[A-Za-z_]\w*\b/g;
  } else if (format === "py" || format === "sh" || format === "bash" || format === "rb") {
    kwSet = format === "py" ? KEYWORDS.py : format === "rb" ? KEYWORDS.rb : KEYWORDS.sh;
    re = /#[^\n]*|"""[\s\S]*?"""|'''[\s\S]*?'''|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|\b0x[0-9a-fA-F]+\b|\b\d+(?:\.\d+)?\b|\b[A-Za-z_]\w*\b/g;
  } else {
    re = /\/\/[^\n]*|\/\*[\s\S]*?\*\/|(?:#[^\n]*)|`(?:\\.|[^`\\])*`|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|\b0x[0-9a-fA-F]+\b|\b\d+(?:\.\d+)?\b|\b[A-Za-z_]\w*\b/g;
  }

  let last = 0;
  for (const m of text.matchAll(re)) {
    if (m.index > last) appendToken(out, "", text.slice(last, m.index));
    const tok = m[0];
    if (tok.startsWith("//") || tok.startsWith("/*") || tok.startsWith("--") ||
      (tok.startsWith("#") && (format === "py" || format === "sh" || format === "bash" || format === "rb" || format === "php"))) {
      appendToken(out, "tok-com", tok);
    } else if (tok.startsWith("#")) {
      appendToken(out, "tok-kw", tok); // C/C++/C# preprocessor directive
    } else if (tok.startsWith('"') || tok.startsWith("'") || tok.startsWith("`")) {
      appendToken(out, "tok-str", tok);
    } else if (/^\d/.test(tok)) {
      appendToken(out, "tok-num", tok);
    } else if (kwSet.has(caseInsensitive ? tok.toLowerCase() : tok)) {
      appendToken(out, "tok-kw", tok);
    } else if (/^[A-Z][A-Za-z0-9_]*$/.test(tok) && format !== "sql" && format !== "sh" && format !== "bash") {
      appendToken(out, "tok-type", tok);
    } else {
      appendToken(out, "", tok);
    }
    last = m.index + tok.length;
  }
  if (last < text.length) appendToken(out, "", text.slice(last));
}

export function renderCodeView(raw, format) {
  const wrapper = document.createElement("div");
  wrapper.className = "code-viewer";

  const normalized = raw.replace(/\r\n?/g, "\n");
  const lineCount = normalized.split("\n").length;

  const gutter = document.createElement("div");
  gutter.className = "code-gutter";
  gutter.setAttribute("aria-hidden", "true");
  const nums = [];
  for (let i = 1; i <= lineCount; i++) nums.push(String(i));
  gutter.textContent = nums.join("\n");

  const pre = document.createElement("pre");
  pre.className = "code-body";
  const frag = document.createDocumentFragment();

  if (format === "html" || format === "htm" || format === "xml" || format === "vue") {
    tokenizeMarkup(normalized, frag);
  } else if (format === "css" || format === "scss" || format === "less") {
    tokenizeCSS(normalized, frag);
  } else if (format === "json") {
    tokenizeJSON(normalized, frag);
  } else if (format === "yaml" || format === "yml" || format === "ini" || format === "conf" || format === "properties" || format === "toml") {
    tokenizeConfig(normalized, frag);
  } else {
    tokenizeGeneral(normalized, format, frag);
  }

  pre.append(frag);
  wrapper.append(gutter, pre);
  return { root: wrapper, body: pre };
}
