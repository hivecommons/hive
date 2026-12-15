# Crux contract conformance suite

Phase 2 of the rossoctl backends RFC ([#24095](https://github.com/hivecommons/hive/issues/24095),
issue [#24097](https://github.com/hivecommons/hive/issues/24097)). It turns the
[Crux platform contract](https://github.com/hivecommons/crux/blob/main/docs/platform-primitives.md)
(version 1.0, R1 to R52) into a check any `crux.Runtime` backend can run. The result is a table:
requirement ID, `pass`, `gap` or `n/a`, and the evidence.

## How a verdict is reached

- **Probes** call the backend's `crux.Runtime` itself, against stopped fixture agents the backend
  defines (`conformance.Fixtures`). They need no live CLI. Today: R11 (a kick to an unknown agent is refused), R12 (per-agent run-log archive),
  R13 (a definition reads back and launches as declared), R14 (the authorization gates enforce the
  four permission modes, and the advertised capabilities agree with them).
- **Declarations** are the backend author's claims, each with references that the target's
  `VerifyRef` checks. A pass with no reference, or with a reference that does not verify, is a gap:
  "planned" is not evidence. `n/a` needs a reason.
- A failing probe is a gap whatever the declaration says. A requirement with neither is a gap.

## Running it

```go
rep := conformance.Run(ctx, conformance.Target{
	Backend:      "my-backend",
	Runtime:      rt, // any crux.Runtime
	Fixtures:     conformance.Fixtures{Advisory: "a", IssuesOnly: "b", Writer: "c", Merger: "d", Backend: "claude", Model: "sonnet"},
	Declarations: myDeclarations,
	VerifyRef:    conformance.SourceRefVerifier(srcRoot),
})
rep.WriteMarkdown(os.Stdout)
```

The Crux baseline is `TestCruxBaseline`: CI runs it on every change, and `go test -run TestCruxBaseline -v`
in this directory prints the table. Every priority requirement (R1 to R4, R10 to R14, R16 to R18, R43 to
R52) must pass on Crux. Crux's declarations (`CruxDeclarations`) cite source files and symbols, so the
baseline fails when the cited code moves.

Not yet covered: declarations and probes for the non-priority requirements (they report as gaps of the
suite), and probes that need a live agent (clear on every run, exclusive delivery under a real kick).
