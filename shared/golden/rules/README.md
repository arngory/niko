# The `rules` field of a subscription and the plan it comes to

The tables of raycontrol's `docs/spec/rules-v1.md` (§5, §6.1, §6.2, §7.4) and the decisions of the spec's owner
of 2026-12-05, as cases. `libcore/nikorules` (`ParseField`, `Resolve`) is held to them by `TestGoldenRules`; the
config generators read the plan.

A case is a directory:

| File | What |
|---|---|
| `rules.json` | the subscription's `rules` field as a node sends it: the manifest's `sig` in the per-key form, `/rules/v1/m/<version>.json.<KEYID>.minisig` |
| `manifest.json` | the client's **own** accepted manifest, in the keys of FORMAT.md §4 that the resolution reads (it stands for one already verified: no signature, no freshness keys). None: the client has accepted no manifest |
| `have.json` | the sets whose files are on the disk and checked, by tag: the file's path, what it holds (`kinds`: 1 names, 2 subnets) and the packages **verified on this device** (installed, signed with a certificate of the set's records) |
| `relays.json` | in one case: what is known of the node's relays |
| `<tag>.entries.json` | in one case: the set's records, to show which of their packages were not verified |
| `plan.json` | the plan: one rule per `enforce` element, in order. The generators read `do`, `tag`, `path`, `kinds`, `packages`; the rest is for the screens. `node` is empty here: who asks for the plan fills it |
| `warnings.json` | what the parser did not take as written. None: nothing |

The inputs are written by hand. `plan.json` and `warnings.json` are written by the test: a missing one is written and
the test fails, to be checked and committed; `NIKO_GOLDEN_UPDATE=1 go test ./nikorules/` writes them all anew.

A set is looked for **by name in the client's own manifest**, and its file and `kind` come from there, never from
the node's word; only a node's own set (`own: true`, tag `own:<name>`) comes by the subscription's hash.

| Case | Rule | What it shows |
|---|---|---|
| `example` | §5 | the specification's own example: block, node, relay, direct on a node's own set |
| `preset-only` | §5 | the mirror off: the hint alone, a plan with no rules |
| `unknown-v` | §5 | another `v`: the field is skipped whole, no plan |
| `unknown-keys` | §5 | unknown members are passed over; a `kind` in a rule is not read |
| `manifest-sig-plain` | §5 | the manifest's `sig` as the plain `<path>.minisig`, which no reader looks for and a node does not serve: not taken, with a warning; the reference and the rules stand |
| `block`, `node`, `direct` | §6.1 | each action: reject, the proxy, past the tunnel |
| `own-set` | §6.1 | block, node and direct on a node's own sets; an own set brings no packages |
| `cdn` | §6.1 | a rule on a `kind: cdn` set is dropped, whatever the action |
| `unknown-action` | §6.1 | an action this client does not know: the rule is dropped, its neighbours stay |
| `unreadable-rule` | §6.1 | an element of `enforce` that does not read stays in its place and is dropped (no action it knows: `unknown-action`; no set's name: `set-name`), and a direct rule below it waits |
| `tag-length` | §5 | a tag is read up to 128 bytes: one of 128 is a set; one of 129 names none — its `sets[]` element is left out, its rule is dropped (`set-name`) with no set shown, the rest applies, and a direct rule below waits |
| `own-tag-clash` | §5 | an own set named as a set of the manifest: dropped |
| `own-without-prefix` | §5 | `own: true` without the `own:` prefix, and the prefix without `own: true`: the set is left out |
| `own-bad-tag` | owner | an own tag is `own:[a-z0-9][a-z0-9-]{0,31}`; a rule on another is dropped (`set-name`) |
| `own-path-not-hash` | owner | an own set's path is `/rules/v1/<its sha256>.txt` and nothing else |
| `own-empty` | owner | an empty own set is a set: its rule is ok and matches nothing |
| `own-too-large` | owner | an own set over 256 KiB is left out |
| `own-too-many` | owner | more than 16 own sets: none of them is taken |
| `own-total-size` | owner | own sets over 1 MiB in all: none of them is taken |
| `bad-path` | §5 | a path outside `/rules/v1/`: the element is left out; a set of the lists is still found by its name |
| `relay-fallback-none` | §6.2, §12 | the entry does not answer (always, in this release), fallback none: refused |
| `relay-fallback-node` | §6.2, §12 | fallback node: through the node |
| `relay-fallback-other` | §6.2 | any other fallback, and none given, read as none |
| `relay-adaptive` | §6.2 | `adaptive` is carried for the screens and changes nothing yet |
| `relay-without-id` | §6.2 | a relay rule that names no relay stays and falls back |
| `relay-on-blocked` | §6.2 | relay on a set that is not `inside-only` (blocked, ads, country): dropped |
| `relay-on-own` | §6.2 | relay on a node's own set: dropped |
| `relay-other-country` | §6.2 | relay on a set of another country than the relay's, where the relay's is known: dropped |
| `not-found` | §7.4, owner | a tag in neither `sets[]` nor the manifest: «set not found» for every action; no fallback rule for relay |
| `not-found-in-sets-only` | owner | a tag the node serves and the client's manifest does not have: the same; the node's file is never used |
| `not-found-no-manifest` | owner | no manifest accepted: nothing of the lists is found; a node's own set still applies |
| `waiting` | §7.4, owner | in the manifest, the file not on the disk yet: «downloading», the rule matches nothing |
| `direct-waits` | §6.1 | a direct rule is applied only when every block, node and relay rule above it is in force: it waits while one of them waits for its file |
| `direct-after-direct` | §6.1 | a direct rule above, in whatever state, holds nothing below it |
| `direct-waits-not-found` | §6.1 | it waits for a rule above it whose set is not found |
| `direct-waits-dropped` | §6.1 | and for one that was dropped (here an action this client does not know) |
| `packages-verified` | owner | the records name two packages, one was verified on this device: the rule has that one |
