---
myst:
  html_meta:
    "description": "cloud-dialin lets remote sites dial in to a Kubernetes cluster over WireGuard."
    "property=og:description": "cloud-dialin lets remote sites dial in to a Kubernetes cluster over WireGuard."
    "property=og:title": "cloud-dialin"
    "keywords": "cloud-dialin, Kubernetes, WireGuard, operator"
---

# cloud-dialin

cloud-dialin is a Kubernetes operator that lets remote sites dial in to a cluster over WireGuard.
It exposes the ports a site declares as ordinary Kubernetes Services.

::::{grid} 1 2 2 2
:gutter: 3

:::{grid-item-card} Tutorials
:link: tutorials/index
:link-type: doc

Learn cloud-dialin by connecting a site step by step.
:::

:::{grid-item-card} How-to guides
:link: how-to/index
:link-type: doc

Solve one task, such as an installation or a backup.
:::

:::{grid-item-card} Reference
:link: reference/index
:link-type: doc

Look up the facts: resources, conditions, metrics, and values.
:::

:::{grid-item-card} Explanation
:link: explanation/index
:link-type: doc

Understand how cloud-dialin works and why.
:::
::::

```{toctree}
:hidden:
:maxdepth: 1

tutorials/index
how-to/index
reference/index
explanation/index
```
