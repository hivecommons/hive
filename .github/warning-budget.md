# Advisory warning budget

The warning-budget check is off by default. To compare a Hive complexity
snapshot captured with static analysis enabled, use the runtime's stored
`<evidence-root>/hivecommons/hive/complexity/<YYYY-MM>.json`:

```sh
python3 .github/scripts/check-warning-budget.py /path/to/snapshot.json
```

`.github/warning-budget.json` records absolute warning counts per analyzer for
one repository. The initial budget of zero for each analyzer is an advisory
target, not a measurement of the existing warning count. It may therefore
report existing findings as above budget. Missing analyzer counts are unknown,
not zero; unbaselined tools are reported separately. The command reports rises
as GitHub warnings and always exits successfully, including on invalid input.
It does not run analyzers, change budgets, or enforce a gate.

Regression tests: `python3 .github/scripts/test-warning-budget.py`. CI runs
them in the `warning-budget-selftest` job of
`.github/workflows/warning-budget-ratchet.yml`, which fails when a test fails.
