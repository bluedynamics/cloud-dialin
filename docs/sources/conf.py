"""Sphinx configuration for the cloud-dialin documentation."""

project = "cloud-dialin"
author = "BlueDynamics Alliance"
copyright = "2026, BlueDynamics Alliance"
html_title = "cloud-dialin"

extensions = [
    "myst_parser",
    "sphinxcontrib.mermaid",
    "sphinx_design",
    "sphinx_copybutton",
]

myst_enable_extensions = ["deflist", "colon_fence", "fieldlist"]
myst_fence_as_directive = ["mermaid"]

# Serve the diagram script from the site, so a reader's browser calls no third party.
mermaid_output_format = "raw"
mermaid_use_local = "mermaid/mermaid.esm.min.mjs"

html_theme = "shibuya"
html_baseurl = "https://bluedynamics.github.io/cloud-dialin/"
html_static_path = ["_static"]
templates_path = ["_templates"]
html_theme_options = {
    "accent_color": "teal",
    "dark_code": True,
    # The AI links load their icons from a third-party host.
    "show_ai_links": False,
    "nav_links": [
        {"title": "GitHub", "url": "https://github.com/bluedynamics/cloud-dialin"},
    ],
}

# crd-ref-docs builds the anchors of the Kubernetes API reference from the type's name.
# The reference page has no anchor for Duration, NetworkPolicyPeer, Protocol or ServiceType.
# The generator cannot be told otherwise: its Kubernetes link comes before its known types.
linkcheck_anchors_ignore_for_url = [
    r"https://kubernetes\.io/docs/reference/generated/kubernetes-api/.*",
]
