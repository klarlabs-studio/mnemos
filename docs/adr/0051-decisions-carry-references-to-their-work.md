# ADR 0051: Decisions carry references to the work they belong to

- **Status:** Accepted, 2026-12-25, by the owner, with one addition: who did it
  and when must be known (sections 4 to 6).
- **Date:** 2026-12-25
- **Deciders:** Felix Geelhaar
- **Builds on:** ADR 0014 (credit assignment), ADR 0049 (expectations tied to
  decisions)
- **Adds:** `Decision.References`, the tables `decision_refs` and
  `decision_ref_history` in every store,
  `decision link` and `decision unlink`, `--ref` on `decision record` and
  `decision list`, and the same on MCP, REST, gRPC and the Go client. Schema
  generation 43 on SQLite.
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
surface that shows a suggestion says so. Accepting one makes it `given`, and
the history keeps both who suggested it and who accepted it. A suggestion never
replaces a `given` reference.

### 4. Who: a person, an agent, a configured user id, or unknown

Every reference and every change to one carries who did it:

| field | meaning |
|---|---|
| `by_kind` | `person`, `agent`, `configured_user` or `unknown` |
| `by_id` | the user's or agent's id; for an agent without its own id, the name its client gives; empty if unknown |
| `by_session` | the agent's session, where it is known |
| `for_user` | the registered user whose credentials or setting an agent used, where known |

ADR 0052 defines the kinds, how an agent is recognised, and the limits of both.
In short: a user id set in the environment is shown as "user id as configured"
and not as a person, because an agent started from that shell has it too. An
agent using a person's token or id is an agent acting for that user. What is not
known is written as `unknown`, never left out and never guessed. The machine's
login name is not read.

### 5. When: the writer's clock, in UTC

The process that writes sets the time: the server on a hosted brain, the CLI or
MCP process on a local one. A time sent by a caller is not used. Every surface
shows it in RFC 3339 with its zone, for example `2026-12-25T22:30:00Z`.

### 6. Storage: the references and their history

```sql
CREATE TABLE decision_refs (
  decision_id TEXT NOT NULL,
  kind        TEXT NOT NULL,
  ref         TEXT NOT NULL,
  origin      TEXT NOT NULL,
  by_kind     TEXT NOT NULL,
  by_id       TEXT NOT NULL,
  by_session  TEXT NOT NULL,
  for_user    TEXT NOT NULL,
  created_at  TEXT NOT NULL,
  PRIMARY KEY (decision_id, kind, ref),
  FOREIGN KEY (decision_id) REFERENCES decisions(id) ON DELETE CASCADE
);
CREATE INDEX idx_decision_refs_ref ON decision_refs(ref);

CREATE TABLE decision_ref_history (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  decision_id TEXT NOT NULL,
  kind        TEXT NOT NULL,
  ref         TEXT NOT NULL,
  change      TEXT NOT NULL,  -- given, suggested, accepted, removed
  by_kind     TEXT NOT NULL,
  by_id       TEXT NOT NULL,
  by_session  TEXT NOT NULL,
  for_user    TEXT NOT NULL,
  changed_at  TEXT NOT NULL,
  FOREIGN KEY (decision_id) REFERENCES decisions(id) ON DELETE CASCADE
);
CREATE INDEX idx_decision_ref_history_decision ON decision_ref_history(decision_id);
```

`decision_refs` holds what is true now, so a lookup by reference stays one
indexed read. `decision_ref_history` gets one line per change and is never
updated. Both are written in the same transaction. Recording the same reference
again changes nothing and adds no line, so the first author stays.

Tables and not a JSON column, because looking up by reference is the point and
needs an index in every store. On Postgres both tables join the list of
tenant-scoped tables, and MySQL follows its own tenant rule.

Recording a decision again adds references and removes none. `decision unlink`
removes one, because a wrong reference must be correctable; the history keeps
that it was there, who removed it and when. Every write goes through the
governed writer.

Who and when are shown with every reference on the CLI, MCP, REST, gRPC, in the
Go client and in the export. `decision show` and its counterparts list the
history too, so a removed link is visible where someone would look for it.

*Clarified on 2026-12-26:* `decision show` and its counterparts list the current
references. The history, with removed ones, is in `decision history` and its
counterparts, next to the decision's versions (ADR 0052), which did not exist when
this section was written.

### 7. Trust does not change

A reference is not evidence. It adds nothing to a belief's trust, to
corroboration or to credit, and a decision with ten references ranks like one
with none.

### 8. An older mnemos keeps working on the same brain

No existing table or column changes. An older mnemos opens the file, reads and
writes decisions, does not see the references, and leaves the new tables and the
schema generation alone. This was tried with a build of 0.141.1's code on a file
of a newer generation that held an extra table.

`ON DELETE CASCADE` is there for that case: an older mnemos that deletes a
decision does not know these tables, and without the cascade the foreign key would
stop it.

A test keeps this true: it opens a generation-43 brain with the last released
mnemos, records and lists decisions, and then finds every reference unchanged.

### 9. Deleting a decision removes everything about its references

When a decision is deleted, the cascade removes its references and their
history in the same transaction. This is a privacy rule as well as tidiness: a
reference can name a private repository or task, so none may stay behind without
its decision.

`decision unlink` is a correction and not a deletion: the removed reference
stays readable in the history. Its help text says so. To remove a reference
without a trace, the decision has to be deleted.

Forgetting or retracting a belief does not delete the decisions that rested on
it, so their references stay. Today the stores can only delete all decisions at
once; the command that deletes a single one (ADR 0052) removes them with it.

Deletion does not reach backups, exports or other copies: a reference in one of
them stays there.

### 10. Exports

The knowledge export (`mnemos audit`, #637) carries decisions with their
references and their history. `--no-references` leaves both out, for a file that goes to
somebody else: they can name private repositories and tasks. It is off by
default, because an export that silently drops data is the fault #637 describes.
The documentation names it next to the export command.

## Consequences

- From a task or pull request to its decisions is one command, and decisions
  without an outcome can be found through finished work.
- Old decisions stay valid without a reference. Nothing is backfilled.
- A link cannot appear or vanish without a trace, and an agent's link is not
  mistaken for a person's.
- Repository names become part of the brain. Whoever shares an export has to
  know the flag.
- Four stores, five surfaces and the client change together. Parity tests over
  the stores hold them in step.

## Alternatives

- **Free-text tags.** Rejected: "633", "#633" and a web address would be three
  tags for one task.
- **Reuse `claims.source_document` or event metadata.** Rejected: a decision is
  neither, and the field means evidence there.
- **Mark a removed reference in `decision_refs` instead of a history table.**
  Rejected: a reference removed and given again, or suggested and then accepted,
  has more than one author, and one row holds one.
- **Reuse `created_by` as it is.** Rejected: it holds one id, does not tell a
  person from their agent, and reads `<system>` when nobody was named.
- **Store the web address.** Rejected: one task has several addresses, and an
  address invites fetching it.
- **Refuse to open a newer file in an older mnemos.** Not needed here, since
  nothing existing changes. It would lock a user out of their brain after a
  downgrade for no gain.
