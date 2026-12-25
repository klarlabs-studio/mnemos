# ADR 0051: Decisions carry references to the work they belong to

- **Status:** Proposed.
- **Date:** 2026-12-25
- **Deciders:** Felix Geelhaar
- **Builds on:** ADR 0014 (credit assignment), ADR 0049 (expectations tied to
  decisions)
- **Adds:** `Decision.References`, the table `decision_refs` in every store,
  `decision link` and `decision unlink`, `--ref` on `decision record` and
  `decision list`, and the same on MCP, REST, gRPC and the Go client. Schema
  generation 42 on SQLite.
- **Refs:** #633, #637

## Context

A decision teaches something only when it is known what it was about and how it
turned out. Today it has an optional outcome and an expectation, and nothing
that names the task, pull request or commit it belongs to. In one real brain on
2026-12-25, 44 of 164 decisions name an issue somewhere in their text, and none
has an outcome: nobody can get from the finished task back to the decision.

Finding the reference in the text at reading time is no answer. "#633" does not
say in which repository, a text search returns decisions that only mention a
number, and a guess that looks like a record is worse than no record.

## Decision

### 1. A reference has a kind and one exact form

| kind | form | example |
|---|---|---|
| `task` | `owner/repo#number` | `klarlabs-studio/mnemos#633` |
| `pull_request` | `owner/repo#number` | `klarlabs-studio/mnemos#632` |
| `commit` | `owner/repo@<full commit id>` | |
| `adr` | `owner/repo:path/to/file.md` | `klarlabs-studio/mnemos:docs/adr/0049-expectations-tied-to-decisions-and-surprise-triggered-revision.md` |

- A short or unclear form (`#633`, a short commit id, a web address) is refused,
  and the error shows the exact form. Nothing is filled in from the current
  folder or its remote.
- Owner and repository are stored in lower case, because GitHub ignores their
  case. Commit ids are stored in lower case too. Paths keep theirs; an absolute
  path or one with `..` is refused.
- A reference is one line of printable text, at most 512 characters.
- A decision holds at most 32 references, given and suggested together. One
  more is refused with that number in the message; none is dropped silently.
- The forms are GitHub's. Another tracker needs its own form, and an ADR.

`--ref owner/repo#633` on a search finds both `task` and `pull_request`, since
GitHub numbers them in one sequence and a person may not know which it is.

### 2. A reference is data

mnemos never opens, fetches or runs what a reference names: not when it is
stored, listed, exported or recalled. Reading GitHub is a separate command that
a person starts, through their own `gh`; it is a later step of #633.

References are never sent to a language model or an embedder.

### 3. A given reference and a suggested one are kept apart

`origin` is `given` or `suggested`. `given` means that whoever recorded the
decision, or linked it later, named the reference. `suggested` means that
mnemos found it in the text; no command writes one yet, and none will without
being asked.

Searches use `given` references unless suggestions are asked for, and every
surface that shows a suggestion says so. Accepting one makes it `given`. A
suggestion never replaces a `given` reference.

### 4. Storage: one table

```sql
CREATE TABLE decision_refs (
  decision_id TEXT NOT NULL,
  kind        TEXT NOT NULL,
  ref         TEXT NOT NULL,
  origin      TEXT NOT NULL,
  created_by  TEXT NOT NULL,
  created_at  TEXT NOT NULL,
  PRIMARY KEY (decision_id, kind, ref),
  FOREIGN KEY (decision_id) REFERENCES decisions(id) ON DELETE CASCADE
);
CREATE INDEX idx_decision_refs_ref ON decision_refs(ref);
```

A table and not a JSON column, because looking up by reference is the point and
needs an index in every store. On Postgres the table joins the list of
tenant-scoped tables, and MySQL follows its own tenant rule.

Recording a decision again adds references and removes none. `decision unlink`
removes one, because a wrong reference must be correctable. Every write goes
through the governed writer.

### 5. Trust does not change

A reference is not evidence. It adds nothing to a belief's trust, to
corroboration or to credit, and a decision with ten references ranks like one
with none.

### 6. An older mnemos keeps working on the same brain

No existing table or column changes. An older mnemos opens the file, reads and
writes decisions, does not see the references, and leaves both the table and the
schema generation alone. This was tried with a build of 0.141.1's code on a file
of generation 42 that held an extra table.

`ON DELETE CASCADE` is there for that case: an older mnemos that deletes a
decision does not know this table, and without the cascade the foreign key would
stop it.

A test keeps this true: it opens a generation-42 brain with the last released
mnemos, records and lists decisions, and then finds every reference unchanged.

### 7. Deletion removes the references

References live and die with their decision. When a decision is deleted, the
cascade removes its references in the same transaction. This is a privacy rule
as well as tidiness: a reference can name a private repository or task, so none
may stay behind without its decision, and nothing keeps a copy or a history of
a removed one. `decision unlink` removes a single one just as completely.

Forgetting or retracting a belief does not delete the decisions that rested on
it, so their references stay. Today the stores can only delete all decisions at
once; a command that deletes a single one gets this behaviour from the cascade.

Files exported earlier are out of reach: a reference in one stays there.

### 8. Exports

The knowledge export (`mnemos audit`, #637) carries decisions with their
references. `--no-references` leaves the references out, for a file that goes to
somebody else: they can name private repositories and tasks. It is off by
default, because an export that silently drops data is the fault #637 describes.
The documentation names it next to the export command.

## Consequences

- From a task or pull request to its decisions is one command, and decisions
  without an outcome can be found through finished work.
- Old decisions stay valid without a reference. Nothing is backfilled.
- Repository names become part of the brain. Whoever shares an export has to
  know the flag.
- Four stores, five surfaces and the client change together. Parity tests over
  the stores hold them in step.

## Alternatives

- **Free-text tags.** Rejected: "633", "#633" and a web address would be three
  tags for one task.
- **Reuse `claims.source_document` or event metadata.** Rejected: a decision is
  neither, and the field means evidence there.
- **Store the web address.** Rejected: one task has several addresses, and an
  address invites fetching it.
- **Refuse to open a newer file in an older mnemos.** Not needed here, since
  nothing existing changes. It would lock a user out of their brain after a
  downgrade for no gain.
