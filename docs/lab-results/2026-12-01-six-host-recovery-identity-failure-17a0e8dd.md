# Six-host full recovery cohort and identity-repair failure — `17a0e8dd`

**Workflow:** [Installation smoke, run 46613945077](https://github.com/cyberducttape/StePanel/actions/runs/46613945077)  
**Exact source:** `17a0e8dd20dcc80fe9f40750e74466d5fd87489c`  
**Hosts:** Ubuntu 24.04, AlmaLinux 9, Rocky Linux 9; Apache and Caddy; MariaDB  
**Result:** The full recovery matrix passed once on all six hosts. The overall
workflow failed afterward in the identity-repair smoke on all six hosts.

All six host containers installed successfully and reported
`recovery matrix passed (1 iteration(s))`, including backup, restore, database,
termination, suspension, broker-interruption, and deployment recovery cases.
The follow-on identity-repair smoke also passed its database-checkpoint,
mapping-commit, and mid-reconciliation interruption checks. Finalization then
refused to complete because a retired identity still owned a `failed-site`
artifact left under `/var/www/sites/.stepanel-recovery`; the tool correctly
kept StePanel services stopped. This is a failed cohort and does not close the
runtime or repeated-recovery gates.

The smoke created its legacy fixture account with an automatically allocated
UID after the recovery matrix had left retained artifacts. The observed
retired-identity ownership failure is consistent with reuse of an artifact's
numeric UID. The test now selects a fixture UID only after checking that no
account or file under the managed sites tree uses it. This preserves the
production finalizer's fail-closed ownership check. The corrected smoke still
needs an installed-host rerun.
