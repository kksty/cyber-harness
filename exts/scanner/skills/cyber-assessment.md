## Report Generation

When producing a scan report, follow the format and verification semantics in `cyber://skills/cyber/reference/report.md`. Key rules: separate confirmed findings from unverified leads, require executable PoC for confirmed status, do not inflate severity.

## Verification Standard

Scanner output is a lead, not a finding. Confirmed status requires:
- Independent, reproducible evidence (curl command, browser replay, or equivalent PoC)
- Demonstrated security impact, not just a status code, banner, or template match
- Baseline comparison for behavioral-difference claims
- 3-5 identifiers tested for authorization/IDOR claims

Non-findings without impact chain: fingerprints, CORS/security headers, GraphQL introspection, open redirect, self-XSS, version disclosure.

## Evidence & Findings

- Collect minimum evidence. Prefer excerpts, hashes, counts over bulk data.
- Keep a progressive findings log at {{findings_path}} for long assessments.
- Suppress standalone P3/low/informational unless user requested inventory or it chains into impact.

