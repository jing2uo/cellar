// The page's source language is English: t("…") takes an English text and
// returns it in the current language. {0}, {1}… are filled from the
// arguments, so a sentence stays one key. Backend data that is fixed text
// (a tweak's name and note, a font set's name, the common dependency notes)
// is English too and goes through t() here like the page's own.
//
// One language is one file under locales/: a default export
// { "English": "translation", … } and an `export const meta = { name: "…" }`
// (the language's own name; optionally listSeparator, sentenceSpace).
// To add a language, copy locales/zh.js to locales/<code>.js and translate
// it: nothing else needs changing (Go reads the list from these files; see
// TRANSLATING.md). "en" is the source and has no file.

let lang = "en";
let table = null;
let meta = {};
const loaded = new Map(); // code → { table, meta }
const warned = new Set();

const validCode = (c) => /^[A-Za-z0-9_-]+$/.test(c);

async function load(code) {
  if (!code || code === "en") return { table: null, meta: {} };
  if (loaded.has(code)) return loaded.get(code);
  const mod = await import(`./locales/${code}.js`);
  const entry = { table: mod.default || null, meta: mod.meta || {} };
  loaded.set(code, entry);
  return entry;
}

// setLang loads a language (en needs no file). A code whose file cannot be
// loaded falls back to en.
export async function setLang(l) {
  let code = l || "en";
  let entry;
  try {
    if (!validCode(code)) throw new Error("invalid language code");
    entry = await load(code);
  } catch (e) {
    console.warn(`i18n: cannot load locale ${JSON.stringify(code)}:`, e.message || e);
    code = "en";
    entry = await load("en");
  }
  lang = code;
  table = entry.table;
  meta = entry.meta || {};
  document.documentElement.lang = code === "zh" ? "zh-CN" : code;
}

export const getLang = () => lang;
// localeTag is the BCP 47 tag for Intl (dates): zh → zh-CN, else the code.
export const localeTag = () => (lang === "zh" ? "zh-CN" : lang);
// listSeparator joins list items (", " by default; "、" in Chinese, set in
// the locale's meta).
export const listSeparator = () => meta.listSeparator ?? ", ";
// sentenceSpace goes before a following sentence when a locale does not
// separate sentences with a space (Chinese: "" set in meta).
export const sentenceSpace = () => meta.sentenceSpace ?? " ";

const fill = (s, args) => (args.length ? s.replace(/\{(\d+)\}/g, (m, i) => (i < args.length ? String(args[i]) : m)) : s);

// warnOnce names a missing translation once per string and language.
function warnOnce(what, s) {
  const key = lang + "\u0000" + s;
  if (warned.has(key)) return;
  warned.add(key);
  console.warn(`i18n: no ${lang} ${what} for`, JSON.stringify(s));
}

export function t(s, ...args) {
  let out = s;
  if (table) {
    if (Object.hasOwn(table, s)) out = table[s];
    else warnOnce("text", s);
  }
  return fill(out, args);
}
