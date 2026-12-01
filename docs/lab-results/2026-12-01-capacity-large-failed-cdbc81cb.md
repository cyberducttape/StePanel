# 500-site capacity profile failure — `cdbc81cb`

**Workflow:** [Capacity profile, run 46614313730](https://github.com/cyberducttape/StePanel/actions/runs/46614313730)  
**Exact source:** `cdbc81cb94af08c119ec90424acf236094b96b2d`  
**Host:** Rocky Linux 9 KVM, 4 logical CPUs, 10 GiB guest memory  
**Result:** FAIL during provisioning; no traffic measurement was produced.

Guest boot passed in 52 seconds, and installation plus 24 smoke/matrix passes
completed in 1,358 seconds. The large profile then created 344 of 500 sites
before route publication for `cap-345.localhost` returned HTTP 503 from
`POST /api/sites/deploy`. The journal identifies the failure as a vhost helper
route-apply failure; it does not contain the helper's underlying stderr, and
the capacity report files are empty. The run therefore provides no capacity
measurement or certified site limit.

The API already persisted the helper error in route desired state, but emitted
only a generic server log. The follow-up change logs the bounded helper error
with the request ID on route apply/delete failures. A rerun is required to
determine whether this is a transient activation failure or a reproducible
product defect. Production remains **NO-GO**.
