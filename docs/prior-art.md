# Prior art

Public Pool builds on ideas from several mature projects. This page tries to
describe each one fairly and to say precisely what gap remains. Anything we
haven't verified against current upstream docs is marked `TODO(verify)`. If you
maintain one of these projects and something here is wrong, please open an
issue.

**The gap:** none of the projects below is a package that independent people
and organizations install on Kubernetes clusters they already run, to offer
interactive sessions to each other from one front door, with each cluster
keeping the last word on who runs what.

Most of these come from research computing, where the idea started (Research
Pool, ADR-0036). TODO: compare with volunteer and marketplace computing
(BOINC, Golem, Akash) and with multi-cluster Kubernetes tools (Open Cluster
Management, Karmada, Liqo), which a general audience will ask about.

## OSPool and OSDF (PATh)

The OSG/PATh ecosystem federates **batch** capacity contributed by many
institutions (the OSPool, built on HTCondor) and delivers data through the Open
Science Data Federation (OSDF), a network of origins and caches. It is proven at
large scale and is the model for "institutions contribute resources to a shared
pool".

Its main workload is high-throughput batch jobs. Data moves to the jobs through
caches, rather than interactive sessions running next to a site's own file
systems with site-specific POSIX identity. Public Pool may complement it (for
example, a "where can I run" view in the roadmap). TODO(verify): current
OSPool/OSDF scope, and any interactive offerings in the PATh ecosystem.

## NRP Nautilus

The National Research Platform's Nautilus runs **one shared Kubernetes cluster**
spanning hardware at many institutions. Sites contribute nodes into a centrally
operated cluster, and users get namespaces and can run interactive and batch
workloads, including JupyterHub. It shows that Kubernetes works well for
research computing across institutions.

The model differs: participating hardware joins one cluster run by one team.
Public Pool instead leaves each site running its **own** cluster and keeps
site sovereignty (veto, drain, leave) and local identity mapping. TODO(verify): Nautilus's current onboarding
model and whether it supports federating separately operated clusters.

## Chameleon

Chameleon is an NSF-funded testbed that federates **bare-metal** sites built on
OpenStack. Users reserve and fully control hardware for systems research. It
also offers a multi-site model with a single login.

Its target is infrastructure experimentation, not data-adjacent interactive
analysis on production clusters, and it is based on OpenStack rather than
Kubernetes clusters that sites already run. Bare-metal leases appear in our
roadmap only as a possible later item. TODO(verify): current Chameleon
federation and identity details.

## Coder

Coder is an open source platform for remote development environments
(workspaces) defined by templates and provisioned with Terraform, commonly on
Kubernetes. It provides workspace lifecycle, authentication, and IDE access
(including code-server and others) **within one organization's deployment**.

It has no federation of independently operated sites, no data-locality
placement across sites, and no pool-identity-to-site-POSIX mapping.
TODO(verify): current licensing split between open source and enterprise features, and
multi-cluster capabilities.

## Open OnDemand

Open OnDemand (OOD) is the widely deployed web portal for HPC centers. It
provides shell access, file management, job submission, and interactive apps
(JupyterLab, RStudio, desktops) that run through the center's scheduler, using
the center's own accounts. Many research institutions already offer it.

Each OOD instance serves **one center** with that center's logins. There is no
cross-institution front door. Public Pool runs
beside it rather than replacing it. TODO(verify): any OOD federation efforts.

## JupyterHub

JupyterHub (often deployed on Kubernetes with Zero to JupyterHub) spawns
per-user notebook servers, with pluggable authenticators and spawners. It is
the most common way to give researchers browser sessions on Kubernetes.

One hub controls one deployment. Multi-cluster spawning, site sovereignty, and
per-site identity mapping are outside its core design. It is another candidate
backend (roadmap). TODO(verify): current multi-cluster spawner options.

## Summary

| Project | Federates independent sites | Interactive sessions | Kubernetes-native install on existing clusters | Data-locality placement | Per-site POSIX identity mapping |
|---|---|---|---|---|---|
| OSPool/OSDF | Yes (batch, data) | Limited — TODO(verify) | No | Data via caches | No (pool jobs run as site-defined users — TODO(verify)) |
| NRP Nautilus | Hardware into one cluster | Yes | Single shared cluster | Partial | No — TODO(verify) |
| Chameleon | Yes (bare metal) | Via reserved hosts | No (OpenStack) | No | No |
| Coder | No | Yes | Yes (one org) | No | No |
| Open OnDemand | No | Yes | No (HPC portal) | No | Uses center accounts |
| JupyterHub | No | Yes | Yes (one deployment) | No | Via site authenticator config |
| **Public Pool** | Yes | Yes | Yes | No (design, not scheduled) | Yes (`static`, `allocate`) |
