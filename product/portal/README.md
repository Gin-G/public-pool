# Portal

Nothing is built here. The launch pages (sites, apps, "my sessions") are
server-rendered by the FastAPI service in
[`product/services/public_pool`](../services/public_pool/) (`app.py` and
`templates/`), and the operator and site admin pages by the hub console in
[`engine/hub/console`](../../engine/hub/console/).

A separate single-page app (image `public-pool-portal`) stays an option for a
follow-up to [ADR-0006](../../docs/adr/0006-languages.md). Whatever serves
them, these pages must be on a different origin from the sessions hosts
(threat model T-4).
