# Property-based and fuzz tests

> Fleet rule: `.claude/rules/fleet/property-and-fuzz-testing.md`. Run: `make prop` (rapid, 1000 checks), `make fuzz-smoke` (every `Fuzz*`, 10s each).

## Fuzz targets (Go native fuzzing)

| Target | Package | Contract |
|---|---|---|
| `FuzzParseWriteArgs` | `internal/adapters/inbound/a2a` | FuzzParseWriteArgs: any bytes as the write skill's arguments never panic and are either accepted as exactly ONE operation's arguments (named by the document itself) or refused as a 400 invalid-argument problem, never a 5xx. An acc |
| `FuzzParseOptionsArgs` | `internal/adapters/inbound/a2a` | FuzzParseOptionsArgs: any bytes as appointment_options arguments never panic and are accepted or refused as a 400; an accepted request has its four required values, UTC bounds, 0..240 minutes and at most 10 non-blank door codes. |
| `FuzzParseTimestamp` | `internal/adapters/inbound/a2a` | FuzzParseTimestamp: any text never panics; an accepted value is the same instant as the RFC 3339 reading of the text, in UTC; a refusal is a typed invalid argument; blank is refused. |
| `FuzzDecodeStrictAcceptsOnlyOneJSONValue` | `internal/adapters/inbound/a2a` | FuzzDecodeStrictAcceptsOnlyOneJSONValue: any bytes either decode or are rejected; an accepted document is one JSON value (trailing data, including a stray closing bracket, is never accepted), or empty (documented: an absent docume |
| `FuzzRequireTime` | `internal/adapters/inbound/mcp` | FuzzRequireTime: any text never panics; an accepted value is the UTC instant of the RFC 3339 reading; blank is refused; every refusal is a typed invalid argument. |
| `FuzzRescheduleAndBookCommands` | `internal/adapters/inbound/mcp` | FuzzRescheduleAndBookCommands: the write inputs never panic on any text; an accepted command carries the input's own values and UTC window bounds; a refusal is a typed invalid argument. A negative expectedVersion or a blank appoin |
| `FuzzResourceSegment` | `internal/adapters/inbound/mcp` | FuzzResourceSegment: the one model-supplied URI segment of each resource template: no panic; an accepted segment is non-empty, holds no slash, and rebuilds exactly the URI (prefix + segment + suffix), so nothing outside the templa |
| `FuzzDecodeJSONAcceptsOnlyOneJSONValue` | `internal/adapters/inbound/http` | FuzzDecodeJSONAcceptsOnlyOneJSONValue: any request body either decodes or is rejected; an accepted body is exactly one JSON value (trailing data, including a stray closing bracket, is never accepted). |
| `FuzzContainsNULAgreesWithJSONStrings` | `internal/adapters/inbound/http` | FuzzContainsNULAgreesWithJSONStrings: containsNUL never panics on any bytes, and for a JSON string it agrees with the string itself (raw NUL byte or the \u0000 escape found; an escaped backslash followed by "u0000" is not a NUL). |
| `FuzzQueryAndIfMatchParsers` | `internal/adapters/inbound/http` | FuzzQueryAndIfMatchParsers: any raw query string and If-Match header never panic the parsers; every refusal is the parser's typed error; an accepted time is UTC, an accepted If-Match is 0 (no precondition) or a positive version th |
| `FuzzDecodeCursor` | `internal/adapters/inbound/http/page` | FuzzDecodeCursor: any string is either rejected with ErrInvalidCursor or decodes to a position with a non-empty id that re-encodes to a cursor decoding to the same position. |
| `FuzzLimitAndCursorQuery` | `internal/adapters/inbound/http/page` | FuzzLimitAndCursorQuery: any raw query string never panics the query readers, and Limit only ever returns a value inside 1..MaxLimit. |
| `FuzzConsumersHandleEventData` | `internal/adapters/inbound/kafka` | FuzzConsumersHandleEventData: a valid CloudEvents envelope around ANY data, subject and id never panics a consumer, and with never-failing use cases the outcome is nil or a poison classification: a deterministic problem is dead-le |
| `FuzzConsumersHandleRawMessage` | `internal/adapters/inbound/kafka` | FuzzConsumersHandleRawMessage: any bytes on the topic never panic a consumer and are skipped (nil): a message that is not a CloudEvent has no type to dead-letter under. |
| `FuzzValueObjectParsers` | `internal/domain/shared` | FuzzValueObjectParsers: no parser panics on any string, an accepted value reads back unchanged, and a refusal is always the parser's own typed error. |
| `FuzzNewOperatingHours` | `internal/domain/dockcalendar` | FuzzNewOperatingHours: no panic on any input; a refusal is ErrInvalidOperatingHours; an accepted row reads back through its accessors and rebuilds to the same row, and always opens strictly before it closes. |
| `FuzzNewIdentity` | `internal/domain/carrier` | FuzzNewIdentity: no panic on any text; a refusal is one of the identity's typed errors; an accepted identity is a fixed point of its own accessors. |
| `FuzzNewScacAndStatus` | `internal/domain/carrier` | FuzzNewScacAndStatus: SCAC and status parsers never panic and accepted values read back verbatim. |

## Properties (pgregory.net/rapid)

| Test | Package | Property |
|---|---|---|
| `TestTimestampRoundTripProp` | `internal/adapters/inbound/a2a` | TestTimestampRoundTripProp: every instant written in RFC 3339 in any zone parses back to the same UTC instant. |
| `TestIdempotencyKeyShapeProp` | `internal/adapters/inbound/http` | TestIdempotencyKeyShapeProp: a key is valid exactly when it is 1..128 bytes of printable ASCII (0x20..0x7e): an empty key, an over-long one, a control character or any non-ASCII byte makes it invalid. |
| `TestETagRoundTripProp` | `internal/adapters/inbound/http` | TestETagRoundTripProp: the ETag the service writes is read back by If-Match as the same version, weak or strong; "*" and absence mean no precondition (0); zero, negative and non-numeric tags are refused as invalid If-Match. |
| `TestQueryTimeProp` | `internal/adapters/inbound/http` | TestQueryTimeProp: an RFC 3339 query value is returned as its UTC instant; an absent one is the zero time; a repeated one and a non-time are refused as invalid query. |
| `TestCursorRoundTripProp` | `internal/adapters/inbound/http/page` | TestCursorRoundTripProp: Decode(Encode(p)) == p for every position with a non-empty id. |
| `TestPagesConcatenateToTheFullListProp` | `internal/adapters/inbound/http/page` | TestPagesConcatenateToTheFullListProp: walking a keyset-ordered collection page by page returns every row once, in order, never more than `limit` per page, and ends on a page without a cursor. |
| `TestLimitProp` | `internal/adapters/inbound/http/page` | TestLimitProp: Limit accepts exactly the integers 1..MaxLimit and rejects everything else. |
| `TestHandlerErrorClassificationProp` | `internal/adapters/inbound/kafka` | TestHandlerErrorClassificationProp: the error a use case returns decides the message's fate. A deterministic refusal (invalid value objects, a payload that can never apply) is poison and is dead-lettered; anything else (a lost rac |
| `TestDockAppointmentLifecycleProp` | `internal/domain/dockappointment` | TestDockAppointmentLifecycleProp drives one appointment with a long random run of commands and checks every outcome against the model: legal transitions only, one event per accepted change (stamped with the new version), refused c |
| `TestWindowOverlapProp` | `internal/domain/dockappointment` | TestWindowOverlapProp: windows are half-open, so overlap is symmetric, a window overlaps itself, and two windows that only touch ([a,b) and [b,c)) never overlap. |
| `TestNewWindowRulesProp` | `internal/domain/dockappointment` | TestNewWindowRulesProp: NewWindow accepts exactly the windows that end after they start, last at most min(site max, the 4 hour hard cap) and sit on the slot grid, and normalises to UTC. |
| `TestClassifyProp` | `internal/domain/dockappointment` | TestClassifyProp: the arrival status is EARLY before start-tolerance, LATE after start+tolerance and ON_TIME on the closed band between, and it is monotone in the arrival. |
| `TestCheckNoOverlapMatchesBruteForceProp` | `internal/domain/dockappointment` | TestCheckNoOverlapMatchesBruteForceProp: CheckNoOverlap refuses a candidate exactly when some OTHER active appointment on the same door shares an instant with it; cancelled appointments, other doors and the candidate itself never  |
| `TestBookReferencesProp` | `internal/domain/dockappointment` | TestBookReferencesProp: an INBOUND booking needs at least one distinct, non-blank ASN and no cpt id or shipments; an OUTBOUND one needs a cpt id or a shipment and no ASN. |
| `TestGLNCheckDigitProp` | `internal/domain/shared` | TestGLNCheckDigitProp: a 13 digit string with the right GS1 check digit is accepted and returned verbatim; changing any single digit, or the length, or one character to a non-digit, is refused (the mod-10 check detects every singl |
| `TestDoorCodeAndSiteIDProp` | `internal/domain/shared` | TestDoorCodeAndSiteIDProp: both accept exactly 1..64 characters without whitespace, control characters or '/', and an accepted value reads back unchanged. |
| `TestCarrierValueObjectProp` | `internal/domain/shared` | TestCarrierValueObjectProp: a carrier needs a non-blank name of at most 100 characters without control characters, and a SCAC of 2..4 upper-case letters (or none). |
| `TestEnumsRoundTripProp` | `internal/domain/shared` | TestEnumsRoundTripProp: every direction and dock flow parses back to itself, anything else is refused with the typed error, and a flow allows exactly the directions it names. |
| `TestEnumsRefuseEverythingElseProp` | `internal/domain/shared` | TestEnumsRefuseEverythingElseProp: only the exact spellings parse, and an unknown dock flow allows no direction. |
| `TestAvailabilityProp` | `internal/domain/dockcalendar` | TestAvailabilityProp checks the free windows of a door against independent oracles: they lie inside the asked range, are sorted, disjoint, on the slot grid and at least as long as asked; none touches a busy span; each is a window  |
| `TestClosureLifecycleProp` | `internal/domain/dockcalendar` | TestClosureLifecycleProp: closures of one door never overlap while scheduled; a closure that covers an active booking is refused with the booking ids; a lifted closure frees the door again and cannot be lifted twice; the version m |
| `TestIdentityCanonicalFormProp` | `internal/domain/carrier` | TestIdentityCanonicalFormProp: whatever NewIdentity accepts is in canonical form (name trimmed, usdot 1..8 digits, mc written MC<digits> or MX<digits>) and canonical form is a fixed point: building the identity again from its own  |
| `TestCarrierSuspendReinstateProp` | `internal/domain/carrier` | TestCarrierSuspendReinstateProp: a random sequence of suspend and reinstate keeps the invariants: version +1 per accepted change only, ACTIVE has no reason and a zero suspension time, SUSPENDED has both, and CheckCanBook refuses e |

## Not covered, and why

- `dockplan` (reschedule plans and the late-arrival planner): example tests only; its rules read from the calendar and the clock and need a richer generator. Next target.
- `dockbriefing`, `standards`: small pure mappings, already table-tested and pinned to the AsyncAPI contract.
- Application use cases and the REST handlers beyond the decoders and parsers above: example, BDD and integration tests (testcontainers; Docker was not available locally, so `make integration` was not run).
- Projector replay and database-backed behaviour: integration tests cover them.
- The A2A `answer` executor and MCP tool wiring are driven end to end by the existing wire tests; only their argument decoders are fuzzed here.

## Findings

- `decodeStrict` (`internal/adapters/inbound/a2a/skills.go`) and `decodeJSON` (`internal/adapters/inbound/http/response.go`) used `dec.More()` to reject trailing data. `More()` is false before a closing bracket, so a document like `{}}` or `{}]` was accepted. Found by the kit fuzz targets; fixed by requiring the next token to be `io.EOF`. The seeds `{}}` and `{}]` in both fuzz targets are the regression cases.

## Observations (no behavior changed)

- Kafka consumers: with never-failing use cases every `HandleMessage` outcome is `nil` or a `deadLetterError` (poison of a handled type, dead-lettered and committed past); no retryable error is reachable from payload content alone, and the fuzz oracle allows exactly that. `TestHandlerErrorClassificationProp` pins the other direction: deterministic refusals are dead-lettered, every other use case error (a lost race, `ErrIllegalTransition`, context errors, infrastructure errors) is returned unchanged for the capped retry.
- `dockappointment.Cancel` validates the reason before the state, so cancelling a terminal appointment with an invalid reason answers `ErrInvalidReason`, not `ErrIllegalTransition`. The model encodes that order; flagging it in case the other order was intended.
- MCP `requireText` (and `bookInput`/`rescheduleInput`) only refuses the empty string, while the A2A `requireText` also refuses whitespace-only text. A whitespace-only `appointmentId` over MCP reaches the use case and is refused there as `invalid-appointment-id`, so the outcome is the same 4xx class but the layer differs.
- The lifecycle model test drives one long run per check with an explicit loop (5..80 commands, 3:1 weighted toward commands that keep the appointment BOOKED) instead of `t.Repeat`: `t.Repeat` ends runs after a handful of steps, so most checks never reached ETA-then-reschedule sequences (a mutation that kept the ETA across a reschedule survived with `t.Repeat`, and is killed with the loop). The carrier and closure models use the same loop.

## Mutation checks

Each property was run against a deliberately broken copy of the code under test and failed (then reverted): no-show grace ignored; late-ETA tolerance ignored; cancel limited to BOOKED; reschedule keeping the ETA; arrival classification boundary; touching windows overlapping; window end off the slot grid; overlap check ignoring state; OUTBOUND without a reference; GLN weights flipped; door code allowing `/`; dock flow BOTH allowing one direction; free windows rounded the wrong way / dropping an exact-length window; lifted closure still blocking; closure ignoring a booking; reinstate keeping the reason; MC not canonicalised; poison treated as transient and the reverse; `errInvalidPayload` removed from the deterministic set; undecodable data returned bare; `minutes` limit off by one; blank door code accepted; resource URI segment with a slash; negative `expectedVersion`; `If-Match: 0`; DEL accepted in an idempotency key.
