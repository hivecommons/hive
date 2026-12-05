# Advisory warning budget

The warning-budget check is off by default. To compare an existing Hive
complexity snapshot for this repository, captured with static analysis enabled:

```sh
python3 .github/scripts/check-warning-budget.py /path/to/snapshot.json
```

`.github/warning-budget.json` records absolute warning counts per analyzer for
one repository. It starts empty: no measurement has been chosen as a baseline.
Add reviewed `go vet` and `staticcheck` counts from a trustworthy snapshot to
`warnings_by_tool` to enable comparisons. Missing analyzer counts are unknown,
not zero; unbaselined tools are reported separately. The command reports rises
as GitHub warnings and always exits successfully, including on invalid input.
It does not run analyzers, change budgets, or enforce a gate.

Regression tests: `python3 .github/scripts/test-warning-budget.py`.
