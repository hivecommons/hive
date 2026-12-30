# Logo sources and licenses

Every file in this directory is listed here with where it came from and under
which license. Logos are trademarks of their owners and are used for
identification only. See [integrations.md](../../integrations.md).

## Simple Icons (CC0 1.0)

Fetched from [simple-icons/simple-icons](https://github.com/simple-icons/simple-icons) at commit `90646e4bf7f3b89df6c37e65baf3e7bc759a517c`. The SVG files are released under [CC0 1.0](https://github.com/simple-icons/simple-icons/blob/develop/LICENSE.md). The only edit is a neutral `fill="#6b7280"` on the root element so the icon reads on light and dark backgrounds.

| File | Brand | Source URL |
| --- | --- | --- |
| `github.svg` | GitHub | <https://github.com/simple-icons/simple-icons/blob/90646e4bf7f3b89df6c37e65baf3e7bc759a517c/icons/github.svg> |
| `githubcopilot.svg` | GitHub Copilot | <https://github.com/simple-icons/simple-icons/blob/90646e4bf7f3b89df6c37e65baf3e7bc759a517c/icons/githubcopilot.svg> |
| `gitlab.svg` | GitLab | <https://github.com/simple-icons/simple-icons/blob/90646e4bf7f3b89df6c37e65baf3e7bc759a517c/icons/gitlab.svg> |
| `gitea.svg` | Gitea | <https://github.com/simple-icons/simple-icons/blob/90646e4bf7f3b89df6c37e65baf3e7bc759a517c/icons/gitea.svg> |
| `jira.svg` | Jira | <https://github.com/simple-icons/simple-icons/blob/90646e4bf7f3b89df6c37e65baf3e7bc759a517c/icons/jira.svg> |
| `linear.svg` | Linear | <https://github.com/simple-icons/simple-icons/blob/90646e4bf7f3b89df6c37e65baf3e7bc759a517c/icons/linear.svg> |
| `claude.svg` | Claude | <https://github.com/simple-icons/simple-icons/blob/90646e4bf7f3b89df6c37e65baf3e7bc759a517c/icons/claude.svg> |
| `kubernetes.svg` | Kubernetes | <https://github.com/simple-icons/simple-icons/blob/90646e4bf7f3b89df6c37e65baf3e7bc759a517c/icons/kubernetes.svg> |
| `podman.svg` | Podman | <https://github.com/simple-icons/simple-icons/blob/90646e4bf7f3b89df6c37e65baf3e7bc759a517c/icons/podman.svg> |
| `cncf.svg` | CNCF | <https://github.com/simple-icons/simple-icons/blob/90646e4bf7f3b89df6c37e65baf3e7bc759a517c/icons/cncf.svg> |

## Project artwork

Fetched from each project's own repository at the commit named in the URL.
`openshell.svg`, `openbao.svg` and `forgejo.svg` are unmodified. `agent-substrate.png` is the
project's `ate-logo.png` resized to 128 x 128 (the upstream SVG is about
95 KB, over the 20 KB limit below).

| File | Project | License | Source URL |
| --- | --- | --- | --- |
| `openshell.svg` | OpenShell (project mark, not the NVIDIA corporate logo) | [Apache-2.0](https://github.com/NVIDIA/OpenShell/blob/2e5589b2180dd432320adda124c4f7bcede119b5/LICENSE) | <https://github.com/NVIDIA/OpenShell/blob/2e5589b2180dd432320adda124c4f7bcede119b5/docs/brand/assets/openshell-mark.svg> |
| `agent-substrate.png` | Agent Substrate ("Yolo", designed and donated by Nan Hockin) | [Apache-2.0 OR CC-BY-4.0](https://github.com/agent-substrate/substrate/blob/cf5768a075b741511829a207bdfb4e296d4114c7/logo/LICENSE), used here under CC-BY-4.0 | <https://github.com/agent-substrate/substrate/blob/cf5768a075b741511829a207bdfb4e296d4114c7/logo/ate-logo.png> |
| `openbao.svg` | OpenBao | [CC-BY-4.0](https://github.com/openbao/artwork/blob/2387118edc846d2ec82ffd72409a3e0fe3be8519/LICENSE) | <https://github.com/openbao/artwork/blob/2387118edc846d2ec82ffd72409a3e0fe3be8519/color/openbao-color.svg> |
| `forgejo.svg` | Forgejo (logo by Caesar Schinas) | [CC BY-SA 4.0](https://creativecommons.org/licenses/by-sa/4.0/), per the [Forgejo branding page](https://codeberg.org/forgejo/meta/src/commit/9810d8469ab58d4604ed222eb2a47f90d2bc03fc/branding/README.md#logo) | <https://codeberg.org/forgejo/forgejo/src/commit/31bfb80c03287ab527eca7a72a2bbb029e2a43ab/assets/logo.svg> (the same artwork as the branding repository's `forgejo.svg`, without its RDF license metadata block) |

The same four files are served on the hub landing page from
`src/pkg/hub/static/integrations/`, next to copies of `podman.svg` and
`kubernetes.svg` from the Simple Icons table above.

## Lobe Icons (MIT), inlined in the contributor page

The AI tool tiles on the contributor page (`/contribute`) show these logos ([#28672](https://github.com/hivecommons/hive/issues/28672)). They were copied from [lobehub/lobe-icons](https://github.com/lobehub/lobe-icons) at commit `c71762f85b4eb965f369de91a1063cd5cebbd623`, released under the [MIT license](https://github.com/lobehub/lobe-icons/blob/c71762f85b4eb965f369de91a1063cd5cebbd623/LICENSE) (Copyright (c) 2023 LobeHub). They are not files in this directory: each SVG is inlined in the `EMB` table of `src/pkg/dashboard/contribute_landing.go`, so the page loads nothing from outside for them. The only edits are taking off `width`, `height`, `style`, `xmlns` and `<title>`, adding `aria-hidden="true"`, because the tool's name is written beside the logo, and, for Codex, dropping the opaque white rounded square Lobe Icons draws behind the logo, which would read as a white tile on a dark skin ([#28672](https://github.com/hivecommons/hive/issues/28672) keeps the glyph alone). The one-colour logos draw in `currentColor`, so they follow the text colour of the light, dark and custom skins.

| Tool | Tile key | Source file | Source URL |
| --- | --- | --- | --- |
| Claude Code | `claude` | `claudecode-color.svg` | <https://github.com/lobehub/lobe-icons/blob/c71762f85b4eb965f369de91a1063cd5cebbd623/packages/static-svg/icons/claudecode-color.svg> |
| OpenAI Codex | `codex` | `codex-color.svg` | <https://github.com/lobehub/lobe-icons/blob/c71762f85b4eb965f369de91a1063cd5cebbd623/packages/static-svg/icons/codex-color.svg> |
| GitHub Copilot | `copilot` | `githubcopilot.svg` | <https://github.com/lobehub/lobe-icons/blob/c71762f85b4eb965f369de91a1063cd5cebbd623/packages/static-svg/icons/githubcopilot.svg> |
| Cline | `cline` | `cline.svg` | <https://github.com/lobehub/lobe-icons/blob/c71762f85b4eb965f369de91a1063cd5cebbd623/packages/static-svg/icons/cline.svg> |
| Pi (pi.dev) | `pi` | `pi.svg` | <https://github.com/lobehub/lobe-icons/blob/c71762f85b4eb965f369de91a1063cd5cebbd623/packages/static-svg/icons/pi.svg> |
| Goose | `goose` | `goose.svg` | <https://github.com/lobehub/lobe-icons/blob/c71762f85b4eb965f369de91a1063cd5cebbd623/packages/static-svg/icons/goose.svg> |
| OpenRouter | `openrouter` | `openrouter.svg` | <https://github.com/lobehub/lobe-icons/blob/c71762f85b4eb965f369de91a1063cd5cebbd623/packages/static-svg/icons/openrouter.svg> |
| vLLM | `vllm` | `vllm-color.svg` | <https://github.com/lobehub/lobe-icons/blob/c71762f85b4eb965f369de91a1063cd5cebbd623/packages/static-svg/icons/vllm-color.svg> |
| Google Antigravity | `agy` | `antigravity-color.svg` | <https://github.com/lobehub/lobe-icons/blob/c71762f85b4eb965f369de91a1063cd5cebbd623/packages/static-svg/icons/antigravity-color.svg> |
| OpenHands | `openhands` | `openhands-color.svg` | <https://github.com/lobehub/lobe-icons/blob/c71762f85b4eb965f369de91a1063cd5cebbd623/packages/static-svg/icons/openhands-color.svg> |

Lobe Icons had no logo at that commit for Bob, LiteLLM, llm-d, Oh My Pi, Apple MLX or watsonx.ai. Their tiles, and the **Other** tile, keep the hive's own drawn symbol, which contains no third-party artwork.

## Text badges (generated, no third-party asset)

When these badges were made, no clearly redistributable logo was found for the
projects below, or the brand guidelines did not permit redistribution. Each file
is a small SVG generated in this repository (rounded rectangle plus the project
name). It contains no third-party artwork and is covered by the repository
license. Since then the contributor page tiles use the Lobe Icons logos listed above for Codex, Goose, Pi, Antigravity, OpenHands, vLLM and
OpenRouter; the documentation keeps the text badges below.

| File | Project | Note |
| --- | --- | --- |
| `goose-badge.svg` | Goose | no redistributable logo found |
| `antigravity-badge.svg` | Google Antigravity | no redistributable logo found |
| `codex-badge.svg` | OpenAI Codex | no redistributable logo found |
| `openai-agents-badge.svg` | OpenAI Agents API | no redistributable logo found |
| `omnigent-badge.svg` | Omnigent | no redistributable logo found |
| `opensandbox-badge.svg` | AAIF OpenSandbox | no redistributable logo found |
| `gateway-badge.svg` | OpenAI-compatible gateways (vLLM, llm-d, LiteLLM, watsonx, OpenRouter) | no redistributable logo found |
| `bob-badge.svg` | IBM Bob | no redistributable logo found |
| `pi-badge.svg` | Pi | no redistributable logo found |
| `aider-badge.svg` | Aider | no redistributable logo found |
| `kilo-badge.svg` | Kilo Code | no redistributable logo found |
| `muse-badge.svg` | Muse Code | no redistributable logo found |
| `opencode-badge.svg` | OpenCode | no redistributable logo found |
| `omp-badge.svg` | Oh My Pi | no redistributable logo found |
| `openhands-badge.svg` | OpenHands | no redistributable logo found |
| `gemini-badge.svg` | Gemini | no redistributable logo found |
| `qwen-badge.svg` | Qwen Code | no redistributable logo found |
| `crush-badge.svg` | Crush | no redistributable logo found |
| `gh-aw-badge.svg` | GitHub Agentic Workflows | no redistributable logo found |
| `keystore-badge.svg` | Hive built-in keystore | Hive feature, no third-party project |

## Rules for adding a logo

- Prefer the project's own brand page or a Simple Icons SVG (CC0). For the contributor page's AI tool tiles, Lobe Icons (MIT) is the chosen source (#28672).
- Record the exact source URL and license here in the same PR.
- Keep each SVG under 20 KB with no scripts, external references, or embedded images. Use a small PNG (128 px) when the upstream SVG is larger.
- If no redistributable asset exists, add a text badge instead of copying a logo.
