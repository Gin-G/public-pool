# Copyright Public Pool contributors
# SPDX-License-Identifier: Apache-2.0
"""Public Pool hub product services (FastAPI): the launch pages (/app) and the
sessions API (/api/v1/sessions*).

app.py serves them; hub.py calls the engine's internal API, which does the authorizing. Never
imports or embeds engine internals (ADR-0001, ADR-0006). The other operations in
product/api/openapi.yaml have no handler yet.
"""
