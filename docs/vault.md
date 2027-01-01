# Indexing a folder of notes

`mnemos vault` indexes files and links in a folder of Markdown notes. It leaves the notes
unchanged and runs locally.

```sh
mnemos vault add ./notes
mnemos vault index
mnemos vault links start.md
mnemos vault links people/ada.md --backlinks
mnemos vault check
```

Paths passed to `vault links` are relative to the vault. Run `mnemos vault index` to refresh
an existing index and apply the current link rules.

## How wiki links match

An exact path or file name match wins. If there is no exact match, `[[Ada]]` can lead
to `ada.md` when it is the only note that matches without case. The same rule applies
to paths and to links with a heading or alias, such as `[[people/Ada#Notes|read more]]`.
The comparison uses Unicode case folding, so `[[ÖL]]` can also find `öl.md`.

`vault links` and `vault links --backlinks` mark these links as “matched without case.”
In JSON they have `"case_insensitive": true` and keep `"status": "explicit"`.
`vault check` counts them as resolved. When several notes match without case, the link
is ambiguous and `vault check` lists the candidates as it does for other ambiguous links.

See [ADR 0054](adr/0054-an-index-of-a-folder-of-notes.md) for what the index stores and
which files it leaves out.
