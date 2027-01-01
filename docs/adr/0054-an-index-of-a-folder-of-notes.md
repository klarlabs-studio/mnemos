# ADR 0054: Mnemos indexes a folder of notes: files and links, not claims

- **Status:** Accepted, 2026-12-29, by the owner
- **Date:** 2026-12-29

## Context

People keep notes as Markdown files that link to each other, and want Mnemos to know them without moving them into another program.
Ingesting them as text turns every sentence into evidence for claims. That loses what the user wrote themselves: which notes there are and
which link to which. A link is not a statement about the world, and two notes with one name are not one person.

## Decision

1. **A vault is a folder the user registers.** Its files are the source of truth and are never written. No model is called, nothing uses
   the network, and no claims are extracted.
2. **The index is a SQLite file of its own** in the Mnemos data folder, one per vault, outside the brain. It can be deleted and built
   again. It holds paths, hashes, link text and positions, titles and types, and no note bodies. The brain's schema does not change.
3. **A record beside the index** keeps what the files do not say: recorded moves, the ID of each explicit `id:`, and IDs not to be given out
   again. It is replaced atomically. Index, record and registry are readable by the user only. They are opened only as ordinary files, and a vault ID in the
   registry is used only in the form Mnemos makes, so nothing outside the Mnemos folder is written or deleted through them.
4. **Identity.** A source's ID comes from the vault and its path, or from the `id:` in its front matter. It survives a rename only by that
   `id:` or by a move the user records with `vault move`. Equal content, or Git's rename detection, never does: duplicates are legal.
5. **Links** are explicit (one file), unresolved (none) or ambiguous (several, all listed, none chosen): an exact path first, then a unique
   file name. All are written by the user. Inferred or verified edges, if they come, are kept apart from these.
6. **What is left out** by default: hidden files, names that usually hold secrets, every symbolic link, files that are not regular or are
   over 10 MiB (notes over 2 MiB). Each is reported with a reason.
   The names that usually hold secrets, of files and folders alike, in any capitals:
   - ending in `.env`, `.pem`, `.key`, `.p12` or `.kdbx`, or starting with `id_rsa`, `id_dsa`, `id_ecdsa` or `id_ed25519`;
   - containing `secret` or `credential`;
   - containing `password`, `passwd`, `passphrase`, `passwort`, `passwoert`, `passwört`, `kennwort`, `kennwoert`, `kennwört` or
     `zugangsdaten`, anywhere in the name (`Wlanpasswort`);
   - one of these words with `-`, `_` or blanks inside (`pass-word`, `Zugangs Daten`), there as whole word parts only
     (`compass word` is none).

   A note about such a topic is let in one by one: `vault include <file>`, taken back with `--remove`. The exact path is kept in the
   vault's entry; there are no patterns. A folder left out stays out with all that is in it. A note that is left out on a later run is
   removed from the index. What a run deletes is overwritten in the file, and the file is then rewritten, so that what earlier runs
   left behind goes too. The home folder, anything above it and the file system's root cannot be a vault. A folder
   is read through handles that cannot be led elsewhere by a link swapped in while reading.
   That holds from the file system's root down, so a vault below a folder that can be passed through but not listed is refused.

7. **What is code is decided by a Markdown parser** (goldmark v2, taken over v1 because v1 gets fixes only and v2 no longer
   slows down on unclosed links), so that a link in a code block or span is never taken for a link, also
   inside lists and quotes. Its block parsers and the inline parsers for code, autolinks and HTML are used. Its link parser is not needed, and its
   link reference definitions are off: their time grows with the square of the note. Links are found by Mnemos's own patterns.

8. **Versions.** The index file and the record each carry a format number. An index of another format is built again from the files and
   the record, on the next command that needs it. A record of a newer format is neither read nor written: the command says to upgrade.
9. **A note is read once and let go**, so memory does not grow with the size of the vault's notes. A note the parser fails on is left
   out, said so, and keeps what was indexed before.

## Consequences

- A second `index` with nothing changed changes nothing; a file that changes while being read keeps what was indexed before.
- No query joins the index with claims. Later slices that cite a note refer to it by ID and revision.
- Secrets are recognised by name only. A secret written inside a note is not detected; the index does not store note text.
- Case-only path differences are reported, not resolved.

## Amendment — 2027-01-01 (#674)

The exact path and file name rules still apply first. A wiki link with no exact match
uses Unicode case folding on the existing NFC-normalized note paths and link targets.
One matching note gives an explicit link marked as matched without case. Several
matches are ambiguous and their candidates are listed as usual. Matching uses the paths
in the index, so the file system's case rules play no part.

## Limits

Left as they are in this first slice. None of them changes a note.

- **Names that are not recognised:** other words (`PIN`, `TAN`, `login`) and other languages.
- **A note let in by name** is named by its normalised path, so the same name in the other Unicode form is let in too, where a file
  system keeps the two apart.
- **Links that are not read:** reference-style links (`[a][ref]`), HTML links, bare and angle-bracket addresses, links in front matter.
- **Rare spellings that are left out:** brackets nested more than once in a link label, parentheses nested more than three deep in a
  destination, a destination with spaces outside `<…>`, an escaped `#` in a destination.
- **Unusual spellings that are read wrongly or not at all:** `[[…]]` inside a link's title is read as a link; a link label with an
  escaped `\[` is not read; a wiki link written directly against a bare web address is taken as part of the address.
- **Hard links** are read as ordinary files. Making one needs local access to the file system and to the target.
- **A folder named as a link** is followed to where it leads, which `add` and `inspect` show.
- **An `id:` moved from one note to another** between two runs looks the same as a moved file, so the identity goes with the `id:`.
- **A folder above the vault that can be passed through but not listed** refuses the vault.
- **Whoever can write Mnemos's own folder** can still lead it elsewhere: a linked store folder is followed, and a store file can be swapped
  between its check and its opening.
- **A process killed between writing the record and the index** leaves the record one run ahead until the next `index`.

## Not chosen

- **Tables in the brain:** every backend and every older version would have to follow a schema change for data that can be rebuilt.
- **Matching renamed files by content:** two equal files would take each other's history.
- **Treating links as relationships between entities:** navigation is not a claim.
