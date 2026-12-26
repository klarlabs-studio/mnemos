# ADR 0052: Decisions keep who, when and their earlier versions

- **Status:** Accepted, 2026-12-26, by the owner, including `decision delete` and
  its limits (sections 8 and 9).
- **Date:** 2026-12-25
- **Deciders:** Felix Geelhaar
- **Builds on:** ADR 0014 (credit assignment), ADR 0049 (expectations tied to
  decisions); shares its "who" with ADR 0051
- **Adds:** the tables `decision_versions` and `decision_deletions` and the
  columns `decided_by_kind` and `decided_by` in every store; `decision history`
  and `decision delete`; who and when on every surface. Schema generation 42 on
  SQLite.
- **Refs:** #638

## Context

A decision should say who made it, who recorded it and when. Today it holds one
recorder id, which not every surface shows, and does not tell a person from an
agent working for them. Three things happen without a trace:

- Recording a decision again under its id replaces its text. Without an outcome
  in the new record, it also clears the outcome it had.
- Attaching an outcome stores neither who did it nor when.
- Attaching an outcome to a decision that does not exist changes nothing and
  reports success.

## Decision

### 1. Who recorded it: what mnemos sees

Every change carries `by_kind`, `by_id`, `by_session` and `for_user`. mnemos
fills them from the call and the process.

| `by_kind` | shown as | meaning |
|---|---|---|
| `person` | person | a token issued to a user, on REST or gRPC |
| `agent` | agent | an agent's token, a call through MCP, or a CLI run by a recognised agent |
| `configured_user` | user id as configured | `MNEMOS_USER_ID` or `--as` is set, and nothing proves who is typing |
| `unknown` | unknown | everything else |

- A user id in the environment is a setting, not a proof: every agent started
  from that shell inherits it. So the CLI never records `person`.
- When an agent uses a person's token or id, `for_user` holds that id.
- The machine's login name is not read.
- This is a record and not a proof. A program that holds a person's token and
  gives no sign of being an agent is recorded as that person.

### 2. How the CLI recognises an agent

| Agent | Sign | Session | Evidence on 2026-12-25 |
|---|---|---|---|
| Claude Code | `CLAUDECODE` | `CLAUDE_CODE_SESSION_ID` | seen in a running session |
| Codex | `CODEX_THREAD_ID` | the same | named in the installed program, 0.177.4 |
| OpenCode | `OPENCODE` | none found | set in the installed program, 1.19.6 |
| Gemini CLI | `GEMINI_CLI` | `GEMINI_CLI_SESSION_ID` | its documentation; the session variable is in the installed program |
| Cursor | `CURSOR_AGENT` | none found | from detection libraries only |
| any other | `AI_AGENT` | none | a proposed common variable; its value is the name |

- Before a row ships, it is checked in a command run by that agent. A row that
  cannot be checked says so in the code.
- An agent started by another one inherits its variables. If more than one agent
  is recognised, all are named and the session is left empty, since it is not
  clear which one wrote.
- `NETRUN_SESSION_ID` means a supervised session. A person can work in one too,
  so on its own it does not make the writer an agent: the kind stays
  `configured_user` or `unknown`, and the session is stored as `netrun:<id>`.
- An agent that sets none of these is recorded as `configured_user` or
  `unknown`, never as a person.

### 3. Who decided: what the recorder states

mnemos cannot see who decided. `--decided-by person:<name>` or `agent:<name>`
states it, and it is shown as a statement: "decided by Felix (person), as stated
by claude-code (agent)". Without it the value is `unknown`. It is never filled
from the recorder: an agent that writes down a person's decision would otherwise
appear as the one who decided.

### 4. When

The process that writes sets the time. All surfaces show UTC in RFC 3339. The
time a decision was made (`chosen_at`) can still be given, since a decision is
often recorded later; the time of recording cannot.

### 5. Earlier versions

```sql
CREATE TABLE decision_versions (
  decision_id  TEXT NOT NULL,
  version      INTEGER NOT NULL,
  change       TEXT NOT NULL,  -- recorded, revised, outcome_attached, imported
  payload_json TEXT NOT NULL,
  by_kind      TEXT NOT NULL,
  by_id        TEXT NOT NULL,
  by_session   TEXT NOT NULL,
  for_user     TEXT NOT NULL,
  changed_at   TEXT NOT NULL,
  PRIMARY KEY (decision_id, version),
  FOREIGN KEY (decision_id) REFERENCES decisions(id) ON DELETE CASCADE
);
```

`decisions` keeps the current state, so reads and searches do not change. Each
change adds one line with the whole decision after it, the current state
included, in the same transaction. The payload carries its own format number.
Of two writers at once, the key stops the second, which reads again and takes
the next number. Recording the same again adds nothing.

| Field | When recorded again |
|---|---|
| statement, plan, reasoning, risk, alternatives | replaced |
| outcome, scope, decided by | replaced when given, kept when empty |
| beliefs | added, never removed |
| `chosen_at`, `created_at`, first recorder | kept |

**Clarified on 2026-12-26, no new decision:**

- The failed outcome and the refuted beliefs of a decision follow the rule for
  the outcome: replaced when given, kept when empty.
- The scope is one value. A given service, environment or team replaces all
  three.
- An empty value never removes an outcome or a scope. To correct a wrong one,
  record the decision again under its id with the right value; the wrong one
  stays readable in the history. When there is no right value, or the wrong one
  must not stay readable, only `decision delete` removes it. The help text and
  the documentation say this where they describe recording again.

All stores follow this table; the memory store differed until now. Attaching an
outcome to a decision that does not exist is an error.

**Size, measured on 2026-12-26 (SQLite).** A version holds the whole state, so
it grows with the text and with the number of beliefs. For a decision with about
1,500 characters of text and three alternatives:

| Beliefs | One version | 50 versions add to the file |
|---|---|---|
| 5 | 1.9 KB | 200 KB |
| 20 | 2.5 KB | 200 KB |
| 200 | 9.3 KB | 460 KB |

Up to about 4 KB a version takes one page of the file, whatever its size.
Nothing is pruned: most decisions are recorded once, and recording the same
again adds nothing.

**Between brains.** Versions stay in the brain that wrote them. `mnemos push`,
`pull` and `global` promotion carry no decisions at all, and `mnemos audit`
leaves them out until #637. `audit` and `push` say how many decisions stay
behind. A copy of the database keeps everything.

### 6. Decisions stored before

They stay valid, and nothing is written for them until they change. They show
the stored recorder id with the kind `unknown`, and `<system>` as unknown. At
the first change, the state before it is saved as version 1, `imported`.

### 7. An older mnemos on the same brain

It ignores the new tables and columns and leaves them alone. If it changes a
decision, the last version no longer matches the current row. mnemos then says
that the decision was changed by a version that keeps no history, with author
and time unknown, instead of naming the wrong author. A test does this with the
last released mnemos.

### 8. Deleting one decision

Recording again no longer removes text that should not be there, such as a
password or a name. `mnemos decision delete <id>` does. It asks for
confirmation. It is not offered over MCP: an agent must not remove its own
traces with a tool made for people. An agent that runs the CLI can still do it,
and then the line below names it.

It removes, in one transaction:

- the decision and all its versions;
- its links to beliefs, its expected outcome (stored in `claim_expectations`
  under the decision's key) and associations that name it;
- its id from incidents;
- its references and their history (ADR 0051);
- its search vector, which is made from its text (clarified on 2026-12-26).

It does not remove the beliefs, actions and outcomes it was linked to, nor the
episodes a text came from. The command says so and names what stays. The history
of a belief can still name the decision's id, never its text, and what beliefs
gained or lost through the decision goes with the next consolidation (clarified
on 2026-12-26).

**What deletion does not reach:** backups, exports, copies and replicas of the
database, server and agent logs, and anything already sent to a model or another
program. The command and the documentation say this. A password that was recorded
must be changed, not only deleted.

**The database's own files, clarified on 2026-12-26.** SQLite only marks deleted
text as free space. Overwriting it in the deletion alone is not enough: recording
a decision again, and rows that move between pages, leave copies no deletion can
find. In a test with SQLite, the text stayed in up to 12 of 12 files that way,
and in none when every write overwrote. So every transaction that writes a
decision on SQLite or a local libSQL file runs with `secure_delete`, and a
deletion empties the write-ahead log. While another program is reading, that is
not possible, and the command says so.

Not reached are copies that an older mnemos left in free space. They go when the
file is rewritten with `VACUUM`. mnemos does not do that by itself, because a
large brain needs up to twice its size for it and blocks other writers meanwhile.
PostgreSQL frees deleted rows with its next vacuum, MySQL with its next purge.

### 9. One bare line remains

```sql
CREATE TABLE decision_deletions (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  by_kind    TEXT NOT NULL,
  by_id      TEXT NOT NULL,
  by_session TEXT NOT NULL,
  for_user   TEXT NOT NULL,
  deleted_at TEXT NOT NULL
);
```

It says that a decision was deleted, by whom and when. It holds no id and no
text. `decision history --deletions` lists the lines.

This part stands alone: no other table refers to it, and nothing reads it but
that list. Leaving it out removes the table, one write and the list, and changes
nothing else in this ADR.

### 10. Where it is shown

`decision show`, `get_decision`, `query_decisions`, REST, gRPC and the Go client
show who decided, who recorded it and when, who attached the outcome and when,
and the number of versions. Earlier versions: `decision history <id>`, the MCP
tool `decision_history`, `GET /v1/decisions/{id}/history`, a gRPC call and a
client method. Existing fields keep their names and meaning.

## Consequences

- No change to a decision goes unseen, and an agent's work is not shown as a
  person's.
- Many local decisions will read "user id as configured" or "unknown". That is
  what is known.
- Text recorded by mistake stays readable until the decision is deleted.
- A decision takes one stored copy per change. Decisions are few and short.
- The list of agent signs needs care as agents change.

## Alternatives

- **Keep only the earlier state, as schemas and reflexes do.** Rejected: a
  change by an older mnemos could not be told from one with a known author.
- **More columns on `decisions` instead of a table.** Rejected: they hold one
  author each, and the second change removes the first one.
- **Record a CLI user with a configured id as a person.** Rejected: any agent
  not on the list would then be recorded as that person.
- **Ask on the terminal whether a person is there.** Rejected: an agent can
  answer, so it proves nothing.
- **Leave deletion out.** Rejected: the history would take away the only way to
  remove a text.
