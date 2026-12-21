# Translating Cellar

Cellar's own texts are written in English in the page (`t("…")`) and in the
Go backend (`tr("…")`); every other language is one file under
[`locales/`](locales/). Adding a language is adding that file: Go and the
page pick it up by its name, no other file changes.

## Add a language

1. Copy `locales/zh.js` to `locales/<code>.js`, where `<code>` is the
   language tag you want in the settings and in `CELLAR_LANG` (for example
   `pt-BR`, `de`, `tr`; `zh` is taken).
2. Translate the values of the default-exported table. The keys are the
   English source strings: do not change them. They cover the page and the
   fixed texts the Go backend hands it (tweaks, font sets, the common
   dependency notes).
3. Fill in the file's meta line (the language's own name, shown in the
   settings):

   ```js
   export const meta = { name: "Português (Brasil)" };
   ```

   Optional per-language settings in `meta`: `listSeparator` (how list items
   are joined, default `", "`; Chinese uses `"、"`) and `sentenceSpace`
   (`""` for languages that do not put a space between sentences, default
   `" "`).
4. Leave untranslated entries out rather than copying the English: the page
   falls back to English and logs a warning in the console. A file may be
   partial; `zh.js` is the only one that has to be complete.

### File format

One entry per line, double-quoted JSON-style strings, exactly as in
`locales/zh.js`:

```js
const xx = {
  "Settings": "…",
  "Show {0} more": "…",
};

export default xx;
```

Keep the whole entry on one line (Go reads the table with `locales.Lookup`
line by line, and the tests check the format). Write `\"` for a double quote
inside a string and `\\` for a backslash; do not put comments after an
entry on the same line.

### The packaged apps' windows

A packaged app shows a few texts of Cellar's without the GUI: the window
that sets it up on its first run, and the notices when Wine is missing or
Cellar is busy with the app. They are in
[`locales/cli/`](locales/cli/), one `<code>.json` per language, a flat
object keyed by the English source strings (`T("…")` in the Go code):

```json
{
  "Preparing {0}": "…",
  "Cancel": "…"
}
```

The code is matched to the system locale the same way as the GUI's
(`CELLAR_LANG`, then `LANGUAGE`, `LC_ALL`, `LC_MESSAGES`, `LANG`); these
windows do not follow the GUI's language setting. The file is optional: a
language without one, or an entry it leaves out, shows English.
`zh.json` has to be complete.

## Rules

- Keep the `{0}`, `{1}`… placeholders exactly: the same numbers as in the
  English key, in any order.
- Do not end a label in an ellipsis (`…` or `...`); a running status text
  such as "Downloading…" keeps its ellipsis.
- Do not translate technical terms and names: `prefix`, `runner`,
  `override`, `manifest`, `flatpak`, `winetricks` verbs, Windows font family
  names (`Microsoft YaHei`, `SimSun`, …), and product names.
- App data (the names of installed programs, FlatPark packages' own names)
  is not in these files: a package's `.desktop` name is picked by the UI
  language from its `Name[<ll>_<CC>]` / `Name[<ll>]` entries.
- AI-drafted translations are welcome, but a native speaker must review the
  whole file and actually run Cellar in that language before a PR.

## Try it and check coverage

- See the page in your language without changing any setting:
  `CELLAR_LANG=pt-BR` in the environment (it overrides both the user's
  setting and the system locale).
- Build and run (see the `Makefile` and README): `make test` runs the Go
  tests, including the i18n ones, which cover every `locales/*.js`;
  `make cli` builds the windowless binary (`dist/cellar-cli`), and
  `make image && make gui` builds the window (`dist/cellar`) in a podman
  container. `make swap` puts that binary into the local user Flatpak so
  `CELLAR_LANG=pt-BR flatpak run org.flatpark.Cellar` shows it; without the
  Flatpak run `CELLAR_LANG=pt-BR ./dist/cellar` (or `make flatpak` to build
  and install the local Flatpak first).
- Coverage and the missing entries of every language:

  ```sh
  go test ./locales -run TestI18nCoverage -v
  ```

  and of the packaged apps' windows:
  `go test ./locales/cli -run TestCLIStrings -v`.

  `TestI18n` fails on a key that is not an English source string, a
  placeholder mismatch, an entry `locales.Lookup` cannot read, a missing
  `meta.name`, or a `zh.js` that is not complete.
