# Releasing

A release is a git tag on `main`. Pushing `vX.Y.Z` runs
[`.github/workflows/release.yaml`](../.github/workflows/release.yaml)
(ADR-0027 §6). Its `build` job runs in the protected `release` environment
and may push packages; it:

1. refuses a tag whose commit isn't on `main`;
2. builds `public-pool-hub`, `-agent`, `-services` and `-desktop` for linux/amd64 and
   linux/arm64, each with an **SBOM and SLSA provenance attestation**, and
   pushes them to GitHub Container Registry (`ghcr.io/<owner>`), tagged `X.Y.Z` and `sha-<12 hex>`;
3. **signs** each image by digest with cosign, keyless: the signature is tied
   to this workflow at this tag (GitHub's OIDC identity) and logged in
   Sigstore's public transparency log;
4. packages the chart (`charts/public-pool`) as version `X.Y.Z` (appVersion `X.Y.Z`), with those
   exact images pinned **by digest** in its default values, pushes it to
   ghcr.io as `oci://ghcr.io/<owner>/public-pool`, and signs it;
5. verifies every signature it made.

The `publish` job (no package access) then creates a GitHub Release with the
chart, the image list and the verify command, and points new codespaces at
the release.

Every push to `main` also builds signed images, tagged `sha-<12 hex>` only
([`images.yaml`](../.github/workflows/images.yaml)). Nothing is ever tagged
`latest`; the chart refuses it.

What goes into the images is pinned too, and `.github/scripts/check-pins.py`
(CI) fails if it isn't: every GitHub Action by commit SHA, every base image
by digest, the chart's third-party images (OpenBao, Postgres, the preflight
test image) by digest, and every Python dependency, transitive ones
included, by hash in `product/requirements.lock`.

## Cut a release

```bash
git checkout main && git pull
git tag v0.2.0          # vMAJOR.MINOR.PATCH, or v0.2.0-rc.1 for a pre-release
git push origin v0.2.0
```

Watch it under **Actions → release**. A tag that isn't `vMAJOR.MINOR.PATCH[-pre]`
fails before anything is built. Versions are never reused: to fix a bad
release, tag the next patch version.

## Install a release

```bash
helm install pp oci://ghcr.io/gin-g/public-pool --version 0.2.0 \
  -n public-pool --create-namespace -f my-values.yaml
```

## Verify a release

Check the chart and its images before installing. The identity is this
repository's release workflow at the release's tag:

```bash
ID=https://github.com/Gin-G/public-pool/.github/workflows/release.yaml@refs/tags/v0.2.0
ISSUER=https://token.actions.githubusercontent.com
cosign verify ghcr.io/gin-g/public-pool@<chart digest> \
  --certificate-identity "$ID" --certificate-oidc-issuer "$ISSUER"
# each image (digests are in the release notes and the chart's values)
cosign verify ghcr.io/gin-g/public-pool-agent@<digest> \
  --certificate-identity "$ID" --certificate-oidc-issuer "$ISSUER"
# what's in an image, and how it was built
docker buildx imagetools inspect ghcr.io/gin-g/public-pool-agent@<digest> --format '{{ json .SBOM }}'
docker buildx imagetools inspect ghcr.io/gin-g/public-pool-agent@<digest> --format '{{ json .Provenance }}'
```

Install by digest (`helm install … oci://…/public-pool@<chart digest>`) to
be sure you install what you verified.

## Images and your values

The cluster pulls the images from the same registry, so private packages also
need a pull Secret in `global.imagePullSecrets`. Your values file holds only
your own configuration
([`examples/hub-own-config.yaml`](../charts/public-pool/examples/hub-own-config.yaml)
for a hub). To run images you built yourself on top of a released chart, set
`images.<component>.repository`, `tag`, **and** `digest: ""`.

## Configuration

The workflows push with their own `GITHUB_TOKEN` (`packages: write`); there
are no registry secrets. Repository settings:

- **Environment `release`**: Settings → Environments: add **required
  reviewers** and restrict it to tags `v*`, so only an approved release run
  pushes a release.
- **Package access**: packages first pushed by another repository
  (public-pool-src, ADR-0040) refuse this one's workflows. For each: Package
  settings → Manage Actions access → add this repository, role Write.
- **Packages**: after the first push, make `public-pool`,
  `public-pool-hub`, `public-pool-agent`, `public-pool-services` and
  `public-pool-desktop` public
  (Package settings → Change visibility) so clusters pull them without a
  Secret, and link them to this repository.
- **Tags**: Settings → Rules → a tag ruleset for `v*` that only maintainers
  may create.

## Bumping pins

- **Actions:** replace the SHA and the `# vX.Y.Z` comment together:
  `gh api repos/<owner>/<action>/git/ref/tags/<tag>` (dereference an
  annotated tag with `.../git/tags/<sha>`). Prefer releases a couple of
  weeks old.
- **Base images:** update tag and digest together; the digest is the
  multi-arch index's (`docker buildx imagetools inspect <image>:<tag>`).
- **Python dependencies:** change `product/pyproject.toml`, then regenerate
  the lock with hashes:
  `cd product && pip-compile --generate-hashes --allow-unsafe --strip-extras --no-emit-index-url -o requirements.lock pyproject.toml`
  (pip-tools 7.5.2).
