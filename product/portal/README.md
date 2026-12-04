# Portal

The Public Pool web UI: login, dataset search, site list with status, launch
form, and "my sessions". It talks **only** to the product API
(`product/api/openapi.yaml`).

Phase 0: nothing here yet.

## Open question: frontend technology

Not decided. Options to weigh in a follow-up to ADR-0006:

- Server-rendered pages from the FastAPI services (templates + light JS):
  one fewer component, simplest to ship for Phase 1.
- A separate SPA served as static files (image `public-pool-portal`):
  cleaner API boundary, more build tooling.

Constraint either way: the portal must be on a different origin from session
hosts (threat model T-4).
