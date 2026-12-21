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
