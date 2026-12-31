<p align="center">
  <img src="docs/assets/logo.svg" width="84" height="84" alt="">
</p>

<h1 align="center">OpenSI Health</h1>

<p align="center">
  <b>See which SI services are down</b><br>
  One page with the live status of Super Intelligence (AI) services, and of
  other big services.
</p>

<p align="center">
  <a href="https://opensi.health"><img src="https://img.shields.io/website?url=https%3A%2F%2Fopensi.health&label=opensi.health&up_message=live&up_color=2F6B5E" alt="opensi.health is live"></a>
  <a href="https://github.com/opensi-health/opensi-health/actions/workflows/release.yml"><img src="https://github.com/opensi-health/opensi-health/actions/workflows/release.yml/badge.svg?branch=main" alt="Release"></a>
  <img src="https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white" alt="Go 1.27">
  <a href="LICENSE"><img src="https://img.shields.io/badge/licence-AGPL--3.0-2F6B5E" alt="AGPL-3.0 licence"></a>
  <a href="CONTRIBUTING.md"><img src="https://img.shields.io/badge/pull%20requests-welcome-2F6B5E" alt="Pull requests welcome"></a>
</p>

<p align="center">
  <a href="https://opensi.health"><img src="docs/assets/home.webp" width="860" alt="The home page of an instance with watching your own website turned on (SITES_PRIVATE=on): which services have a problem, a box for the address of your own app, and a city at night with a building for each service"></a>
</p>
<p align="center"><sub>The home page with the statuses of 25 December 2026, on an instance with <code>SITES_PRIVATE=on</code>. Without it there is no box for your own app.</sub></p>

OpenSI stands for Open Super Intelligence. The status is open, and the code is
open source.

## What it does

- **Shows what is down right now**, on one page, with the services that have a problem at the top.
- **Keeps a page for each incident**, in the provider's own words, with a timeline.
- **Keeps a history by day** for each service, and publishes a monthly reliability report.
- **Gives every service a badge** for your README, an RSS feed of incidents and a small status API.
- **Says where each status comes from.** Nothing is a guess.

## Where a status comes from

Three signals per service, always labelled:

- **measured**: our own real API calls and endpoint checks
- **official**: the vendor's status page
- **crowd**: user problem reports

The first two decide a status; user reports raise a flag. A check that a
public website answers is a note on the service's page here and never decides
a status. An incident we did not measure ends when the provider's own status
page says it ended.

## Put a status badge in your README

Every line under [Live status](#live-status) is a badge you can copy. Open
this file as text, copy the line of the service you depend on, and paste it
into your own README. The same snippet is on each service's page on the
site. It is free and needs no account.

## Ask it from your coding agent (MCP)

Agents can ask "is Claude down?" before blaming your code. Add the free MCP
server:

```sh
claude mcp add --transport http --scope user opensi https://opensi.health/mcp
```

Every other app is at [opensi.health/ai](https://opensi.health/ai): pick the one
you use. `list_services`, `get_status`, `get_incidents` and `get_impact` only
read and need no account. More in [docs/MCP.md](docs/MCP.md).

### Watch your own website, on your own instance

Watching your own website or API is off by default. On an instance that runs with `SITES_PRIVATE=on`, you type
its address at `/watch`, or tell your agent "watch myapp.com and tell me when
it breaks". The MCP server then has more tools for your own
projects and your alerts, among them `watch`, `my_services`, `alert_me` and
`stop_watching`, which ask you to sign in once.

## Run it

```sh
make dev
```

One Go binary (`opensi`), one MySQL 8 database.
`make dev` needs no API key and no network: see [Local setup](#local-setup).
Adding a service is a YAML change: see [Adding a service](#adding-a-service-yaml-only).

## Live status

The status of every service we track, live from [opensi.health](https://opensi.health).
Each badge is an image you can copy into your own README; the snippet is on each service's page.

<details open><summary><b>LLM APIs</b> (16)</summary>

[![OpenAI status](https://opensi.health/badge/openai.svg)](https://opensi.health/status/openai)
[![Anthropic status](https://opensi.health/badge/anthropic.svg)](https://opensi.health/status/anthropic)
[![Gemini app status](https://opensi.health/badge/gemini-api.svg)](https://opensi.health/status/gemini-api)
[![Azure OpenAI status](https://opensi.health/badge/azure-openai.svg)](https://opensi.health/status/azure-openai)
[![AWS Bedrock status](https://opensi.health/badge/bedrock.svg)](https://opensi.health/status/bedrock)
[![Mistral AI status](https://opensi.health/badge/mistral.svg)](https://opensi.health/status/mistral)
[![Groq status](https://opensi.health/badge/groq.svg)](https://opensi.health/status/groq)
[![DeepSeek status](https://opensi.health/badge/deepseek.svg)](https://opensi.health/status/deepseek)
[![xAI status](https://opensi.health/badge/xai.svg)](https://opensi.health/status/xai)
[![Cohere status](https://opensi.health/badge/cohere.svg)](https://opensi.health/status/cohere)
[![Together AI status](https://opensi.health/badge/together.svg)](https://opensi.health/status/together)
[![Fireworks AI status](https://opensi.health/badge/fireworks.svg)](https://opensi.health/status/fireworks)
[![Cerebras status](https://opensi.health/badge/cerebras.svg)](https://opensi.health/status/cerebras)
[![Perplexity status](https://opensi.health/badge/perplexity-api.svg)](https://opensi.health/status/perplexity-api)
[![Alibaba Qwen status](https://opensi.health/badge/qwen.svg)](https://opensi.health/status/qwen)
[![Moonshot Kimi status](https://opensi.health/badge/kimi.svg)](https://opensi.health/status/kimi)

</details>

<details><summary><b>Gateways</b> (7)</summary>

[![OpenRouter status](https://opensi.health/badge/openrouter.svg)](https://opensi.health/status/openrouter)
[![Vercel AI Gateway status](https://opensi.health/badge/vercel-ai-gateway.svg)](https://opensi.health/status/vercel-ai-gateway)
[![Cloudflare AI Gateway status](https://opensi.health/badge/cloudflare-ai-gateway.svg)](https://opensi.health/status/cloudflare-ai-gateway)
[![Portkey status](https://opensi.health/badge/portkey.svg)](https://opensi.health/status/portkey)
[![LLM Gateway status](https://opensi.health/badge/llmgateway.svg)](https://opensi.health/status/llmgateway)
[![Kong Konnect status](https://opensi.health/badge/kong.svg)](https://opensi.health/status/kong)
[![Requesty status](https://opensi.health/badge/requesty.svg)](https://opensi.health/status/requesty)

</details>

<details><summary><b>Inference platforms</b> (40)</summary>

[![Hugging Face status](https://opensi.health/badge/huggingface.svg)](https://opensi.health/status/huggingface)
[![Replicate status](https://opensi.health/badge/replicate.svg)](https://opensi.health/status/replicate)
[![fal status](https://opensi.health/badge/fal.svg)](https://opensi.health/status/fal)
[![Baseten status](https://opensi.health/badge/baseten.svg)](https://opensi.health/status/baseten)
[![Modal status](https://opensi.health/badge/modal.svg)](https://opensi.health/status/modal)
[![RunPod status](https://opensi.health/badge/runpod.svg)](https://opensi.health/status/runpod)
[![Anyscale status](https://opensi.health/badge/anyscale.svg)](https://opensi.health/status/anyscale)
[![MiniMax status](https://opensi.health/badge/minimax.svg)](https://opensi.health/status/minimax)
[![Voyage AI status](https://opensi.health/badge/voyage-ai.svg)](https://opensi.health/status/voyage-ai)
[![Thinking Machines status](https://opensi.health/badge/thinking-machines.svg)](https://opensi.health/status/thinking-machines)
[![Reflection AI status](https://opensi.health/badge/reflection-ai.svg)](https://opensi.health/status/reflection-ai)
[![Poolside status](https://opensi.health/badge/poolside.svg)](https://opensi.health/status/poolside)
[![Sarvam AI status](https://opensi.health/badge/sarvam.svg)](https://opensi.health/status/sarvam)
[![TypeSafe AI status](https://opensi.health/badge/typesafe-ai.svg)](https://opensi.health/status/typesafe-ai)
[![Crusoe status](https://opensi.health/badge/crusoe.svg)](https://opensi.health/status/crusoe)
[![Nebius status](https://opensi.health/badge/nebius.svg)](https://opensi.health/status/nebius)
[![Lambda Cloud status](https://opensi.health/badge/lambda-labs.svg)](https://opensi.health/status/lambda-labs)
[![Inference.net status](https://opensi.health/badge/inference-net.svg)](https://opensi.health/status/inference-net)
[![Doubleword status](https://opensi.health/badge/doubleword.svg)](https://opensi.health/status/doubleword)
[![Sail Research status](https://opensi.health/badge/sail-research.svg)](https://opensi.health/status/sail-research)
[![Runware status](https://opensi.health/badge/runware.svg)](https://opensi.health/status/runware)
[![FriendliAI status](https://opensi.health/badge/friendliai.svg)](https://opensi.health/status/friendliai)
[![Particle AI status](https://opensi.health/badge/particle-ai.svg)](https://opensi.health/status/particle-ai)
[![Prime Intellect status](https://opensi.health/badge/prime-intellect.svg)](https://opensi.health/status/prime-intellect)
[![WaveSpeedAI status](https://opensi.health/badge/wavespeedai.svg)](https://opensi.health/status/wavespeedai)
[![Relace status](https://opensi.health/badge/relace.svg)](https://opensi.health/status/relace)
[![Novita AI status](https://opensi.health/badge/novita.svg)](https://opensi.health/status/novita)
[![MAKORA status](https://opensi.health/badge/makora.svg)](https://opensi.health/status/makora)
[![Tinfoil status](https://opensi.health/badge/tinfoil.svg)](https://opensi.health/status/tinfoil)
[![io.net status](https://opensi.health/badge/io-net.svg)](https://opensi.health/status/io-net)
[![PrimaLabs status](https://opensi.health/badge/primalabs.svg)](https://opensi.health/status/primalabs)
[![Confidential AI status](https://opensi.health/badge/confidential-ai.svg)](https://opensi.health/status/confidential-ai)
[![Tenstorrent Cloud status](https://opensi.health/badge/tenstorrent.svg)](https://opensi.health/status/tenstorrent)
[![Ornn status](https://opensi.health/badge/ornn.svg)](https://opensi.health/status/ornn)
[![Verda status](https://opensi.health/badge/verda.svg)](https://opensi.health/status/verda)
[![Cerebrium status](https://opensi.health/badge/cerebrium.svg)](https://opensi.health/status/cerebrium)
[![Beam status](https://opensi.health/badge/beam.svg)](https://opensi.health/status/beam)
[![Inception status](https://opensi.health/badge/inception.svg)](https://opensi.health/status/inception)
[![Hyperstack status](https://opensi.health/badge/hyperstack.svg)](https://opensi.health/status/hyperstack)
[![SF Compute status](https://opensi.health/badge/sf-compute.svg)](https://opensi.health/status/sf-compute)

</details>

<details><summary><b>Coding tools</b> (26)</summary>

[![GitHub Copilot status](https://opensi.health/badge/github-copilot.svg)](https://opensi.health/status/github-copilot)
[![Cursor status](https://opensi.health/badge/cursor.svg)](https://opensi.health/status/cursor)
[![Claude Code status](https://opensi.health/badge/claude-code.svg)](https://opensi.health/status/claude-code)
[![Windsurf status](https://opensi.health/badge/windsurf.svg)](https://opensi.health/status/windsurf)
[![Replit status](https://opensi.health/badge/replit.svg)](https://opensi.health/status/replit)
[![Bolt status](https://opensi.health/badge/bolt.svg)](https://opensi.health/status/bolt)
[![Lovable status](https://opensi.health/badge/lovable.svg)](https://opensi.health/status/lovable)
[![v0 status](https://opensi.health/badge/v0.svg)](https://opensi.health/status/v0)
[![OpenAI Codex status](https://opensi.health/badge/openai-codex.svg)](https://opensi.health/status/openai-codex)
[![Warp status](https://opensi.health/badge/warp.svg)](https://opensi.health/status/warp)
[![Sourcegraph status](https://opensi.health/badge/sourcegraph.svg)](https://opensi.health/status/sourcegraph)
[![Amp status](https://opensi.health/badge/amp-code.svg)](https://opensi.health/status/amp-code)
[![CodeRabbit status](https://opensi.health/badge/coderabbit.svg)](https://opensi.health/status/coderabbit)
[![Tabnine status](https://opensi.health/badge/tabnine.svg)](https://opensi.health/status/tabnine)
[![Mintlify status](https://opensi.health/badge/mintlify.svg)](https://opensi.health/status/mintlify)
[![GitHub status](https://opensi.health/badge/github.svg)](https://opensi.health/status/github)
[![Zed status](https://opensi.health/badge/zed.svg)](https://opensi.health/status/zed)
[![Base44 status](https://opensi.health/badge/base44.svg)](https://opensi.health/status/base44)
[![Bubble status](https://opensi.health/badge/bubble.svg)](https://opensi.health/status/bubble)
[![Framer status](https://opensi.health/badge/framer.svg)](https://opensi.health/status/framer)
[![Retool status](https://opensi.health/badge/retool.svg)](https://opensi.health/status/retool)
[![Builder.io status](https://opensi.health/badge/builder-io.svg)](https://opensi.health/status/builder-io)
[![Anything status](https://opensi.health/badge/anything.svg)](https://opensi.health/status/anything)
[![Factory status](https://opensi.health/badge/factory.svg)](https://opensi.health/status/factory)
[![Graphite status](https://opensi.health/badge/graphite.svg)](https://opensi.health/status/graphite)
[![Qodo status](https://opensi.health/badge/qodo.svg)](https://opensi.health/status/qodo)

</details>

<details><summary><b>Apps</b> (39)</summary>

[![Grok status](https://opensi.health/badge/grok.svg)](https://opensi.health/status/grok)
[![NotebookLM status](https://opensi.health/badge/notebooklm.svg)](https://opensi.health/status/notebooklm)
[![Canva status](https://opensi.health/badge/canva.svg)](https://opensi.health/status/canva)
[![Notion status](https://opensi.health/badge/notion.svg)](https://opensi.health/status/notion)
[![Grammarly status](https://opensi.health/badge/grammarly.svg)](https://opensi.health/status/grammarly)
[![Poe status](https://opensi.health/badge/poe.svg)](https://opensi.health/status/poe)
[![Gamma status](https://opensi.health/badge/gamma.svg)](https://opensi.health/status/gamma)
[![Manus status](https://opensi.health/badge/manus.svg)](https://opensi.health/status/manus)
[![Otter.ai status](https://opensi.health/badge/otter.svg)](https://opensi.health/status/otter)
[![Fireflies.ai status](https://opensi.health/badge/fireflies.svg)](https://opensi.health/status/fireflies)
[![Writer status](https://opensi.health/badge/writer.svg)](https://opensi.health/status/writer)
[![Jasper status](https://opensi.health/badge/jasper.svg)](https://opensi.health/status/jasper)
[![Granola status](https://opensi.health/badge/granola.svg)](https://opensi.health/status/granola)
[![Wispr Flow status](https://opensi.health/badge/wispr-flow.svg)](https://opensi.health/status/wispr-flow)
[![Glean status](https://opensi.health/badge/glean.svg)](https://opensi.health/status/glean)
[![Harvey status](https://opensi.health/badge/harvey.svg)](https://opensi.health/status/harvey)
[![Mem status](https://opensi.health/badge/mem.svg)](https://opensi.health/status/mem)
[![Reclaim status](https://opensi.health/badge/reclaim.svg)](https://opensi.health/status/reclaim)
[![Raycast status](https://opensi.health/badge/raycast.svg)](https://opensi.health/status/raycast)
[![Read AI status](https://opensi.health/badge/read-ai.svg)](https://opensi.health/status/read-ai)
[![Fathom status](https://opensi.health/badge/fathom.svg)](https://opensi.health/status/fathom)
[![Copy.ai status](https://opensi.health/badge/copy-ai.svg)](https://opensi.health/status/copy-ai)
[![Beautiful.ai status](https://opensi.health/badge/beautiful-ai.svg)](https://opensi.health/status/beautiful-ai)
[![Superhuman Mail status](https://opensi.health/badge/superhuman.svg)](https://opensi.health/status/superhuman)
[![Gong status](https://opensi.health/badge/gong.svg)](https://opensi.health/status/gong)
[![Hex status](https://opensi.health/badge/hex.svg)](https://opensi.health/status/hex)
[![Speak status](https://opensi.health/badge/speak.svg)](https://opensi.health/status/speak)
[![Copyleaks status](https://opensi.health/badge/copyleaks.svg)](https://opensi.health/status/copyleaks)
[![Heidi status](https://opensi.health/badge/heidi.svg)](https://opensi.health/status/heidi)
[![Freed status](https://opensi.health/badge/freed.svg)](https://opensi.health/status/freed)
[![Legora status](https://opensi.health/badge/legora.svg)](https://opensi.health/status/legora)
[![Hebbia status](https://opensi.health/badge/hebbia.svg)](https://opensi.health/status/hebbia)
[![Rogo status](https://opensi.health/badge/rogo.svg)](https://opensi.health/status/rogo)
[![Elicit status](https://opensi.health/badge/elicit.svg)](https://opensi.health/status/elicit)
[![Julius status](https://opensi.health/badge/julius.svg)](https://opensi.health/status/julius)
[![Dust status](https://opensi.health/badge/dust.svg)](https://opensi.health/status/dust)
[![Langdock status](https://opensi.health/badge/langdock.svg)](https://opensi.health/status/langdock)
[![Fyxer status](https://opensi.health/badge/fyxer.svg)](https://opensi.health/status/fyxer)
[![Circleback status](https://opensi.health/badge/circleback.svg)](https://opensi.health/status/circleback)

</details>

<details><summary><b>Voice, image and video</b> (36)</summary>

[![Midjourney status](https://opensi.health/badge/midjourney.svg)](https://opensi.health/status/midjourney)
[![ElevenLabs status](https://opensi.health/badge/elevenlabs.svg)](https://opensi.health/status/elevenlabs)
[![Runway status](https://opensi.health/badge/runway.svg)](https://opensi.health/status/runway)
[![HeyGen status](https://opensi.health/badge/heygen.svg)](https://opensi.health/status/heygen)
[![Synthesia status](https://opensi.health/badge/synthesia.svg)](https://opensi.health/status/synthesia)
[![Descript status](https://opensi.health/badge/descript.svg)](https://opensi.health/status/descript)
[![VEED status](https://opensi.health/badge/veed.svg)](https://opensi.health/status/veed)
[![Ideogram status](https://opensi.health/badge/ideogram.svg)](https://opensi.health/status/ideogram)
[![Stability AI status](https://opensi.health/badge/stability-ai.svg)](https://opensi.health/status/stability-ai)
[![Higgsfield status](https://opensi.health/badge/higgsfield.svg)](https://opensi.health/status/higgsfield)
[![Luma AI status](https://opensi.health/badge/luma.svg)](https://opensi.health/status/luma)
[![Deepgram status](https://opensi.health/badge/deepgram.svg)](https://opensi.health/status/deepgram)
[![AssemblyAI status](https://opensi.health/badge/assemblyai.svg)](https://opensi.health/status/assemblyai)
[![Cartesia status](https://opensi.health/badge/cartesia.svg)](https://opensi.health/status/cartesia)
[![Hume AI status](https://opensi.health/badge/hume.svg)](https://opensi.health/status/hume)
[![Gladia status](https://opensi.health/badge/gladia.svg)](https://opensi.health/status/gladia)
[![Speechmatics status](https://opensi.health/badge/speechmatics.svg)](https://opensi.health/status/speechmatics)
[![Rev AI status](https://opensi.health/badge/rev-ai.svg)](https://opensi.health/status/rev-ai)
[![D-ID status](https://opensi.health/badge/d-id.svg)](https://opensi.health/status/d-id)
[![Hedra status](https://opensi.health/badge/hedra.svg)](https://opensi.health/status/hedra)
[![Tavus status](https://opensi.health/badge/tavus.svg)](https://opensi.health/status/tavus)
[![Pika status](https://opensi.health/badge/pika.svg)](https://opensi.health/status/pika)
[![OpusClip status](https://opensi.health/badge/opusclip.svg)](https://opensi.health/status/opusclip)
[![Topaz Labs status](https://opensi.health/badge/topaz-labs.svg)](https://opensi.health/status/topaz-labs)
[![Meshy status](https://opensi.health/badge/meshy.svg)](https://opensi.health/status/meshy)
[![Picsart API status](https://opensi.health/badge/picsart-api.svg)](https://opensi.health/status/picsart-api)
[![Black Forest Labs status](https://opensi.health/badge/black-forest-labs.svg)](https://opensi.health/status/black-forest-labs)
[![Speechify status](https://opensi.health/badge/speechify.svg)](https://opensi.health/status/speechify)
[![Recraft status](https://opensi.health/badge/recraft.svg)](https://opensi.health/status/recraft)
[![Riverside status](https://opensi.health/badge/riverside.svg)](https://opensi.health/status/riverside)
[![Creatify status](https://opensi.health/badge/creatify.svg)](https://opensi.health/status/creatify)
[![Colossyan status](https://opensi.health/badge/colossyan.svg)](https://opensi.health/status/colossyan)
[![Sync Labs status](https://opensi.health/badge/sync-labs.svg)](https://opensi.health/status/sync-labs)
[![Rime status](https://opensi.health/badge/rime.svg)](https://opensi.health/status/rime)
[![Soniox status](https://opensi.health/badge/soniox.svg)](https://opensi.health/status/soniox)
[![Decart status](https://opensi.health/badge/decart.svg)](https://opensi.health/status/decart)

</details>

<details><summary><b>Agent and context tools</b> (64)</summary>

[![Qdrant status](https://opensi.health/badge/qdrant.svg)](https://opensi.health/status/qdrant)
[![Zilliz status](https://opensi.health/badge/zilliz.svg)](https://opensi.health/status/zilliz)
[![Chroma status](https://opensi.health/badge/chroma.svg)](https://opensi.health/status/chroma)
[![Jina AI status](https://opensi.health/badge/jina.svg)](https://opensi.health/status/jina)
[![Exa status](https://opensi.health/badge/exa.svg)](https://opensi.health/status/exa)
[![Tavily status](https://opensi.health/badge/tavily.svg)](https://opensi.health/status/tavily)
[![Firecrawl status](https://opensi.health/badge/firecrawl.svg)](https://opensi.health/status/firecrawl)
[![Browserbase status](https://opensi.health/badge/browserbase.svg)](https://opensi.health/status/browserbase)
[![E2B status](https://opensi.health/badge/e2b.svg)](https://opensi.health/status/e2b)
[![Composio status](https://opensi.health/badge/composio.svg)](https://opensi.health/status/composio)
[![Smithery status](https://opensi.health/badge/smithery.svg)](https://opensi.health/status/smithery)
[![Zapier status](https://opensi.health/badge/zapier.svg)](https://opensi.health/status/zapier)
[![CrewAI status](https://opensi.health/badge/crewai.svg)](https://opensi.health/status/crewai)
[![Letta status](https://opensi.health/badge/letta.svg)](https://opensi.health/status/letta)
[![Relevance AI status](https://opensi.health/badge/relevance-ai.svg)](https://opensi.health/status/relevance-ai)
[![Vapi status](https://opensi.health/badge/vapi.svg)](https://opensi.health/status/vapi)
[![LiveKit status](https://opensi.health/badge/livekit.svg)](https://opensi.health/status/livekit)
[![Retell AI status](https://opensi.health/badge/retell.svg)](https://opensi.health/status/retell)
[![Langfuse status](https://opensi.health/badge/langfuse.svg)](https://opensi.health/status/langfuse)
[![Braintrust status](https://opensi.health/badge/braintrust.svg)](https://opensi.health/status/braintrust)
[![Arize status](https://opensi.health/badge/arize.svg)](https://opensi.health/status/arize)
[![Helicone status](https://opensi.health/badge/helicone.svg)](https://opensi.health/status/helicone)
[![Pinecone status](https://opensi.health/badge/pinecone.svg)](https://opensi.health/status/pinecone)
[![LangSmith status](https://opensi.health/badge/langsmith.svg)](https://opensi.health/status/langsmith)
[![Decagon status](https://opensi.health/badge/decagon.svg)](https://opensi.health/status/decagon)
[![Ada status](https://opensi.health/badge/ada.svg)](https://opensi.health/status/ada)
[![Gorgias status](https://opensi.health/badge/gorgias.svg)](https://opensi.health/status/gorgias)
[![Synthflow status](https://opensi.health/badge/synthflow.svg)](https://opensi.health/status/synthflow)
[![Daily status](https://opensi.health/badge/daily.svg)](https://opensi.health/status/daily)
[![Gumloop status](https://opensi.health/badge/gumloop.svg)](https://opensi.health/status/gumloop)
[![StackAI status](https://opensi.health/badge/stackai.svg)](https://opensi.health/status/stackai)
[![Make status](https://opensi.health/badge/make.svg)](https://opensi.health/status/make)
[![Workato status](https://opensi.health/badge/workato.svg)](https://opensi.health/status/workato)
[![Pipedream status](https://opensi.health/badge/pipedream.svg)](https://opensi.health/status/pipedream)
[![Arcade status](https://opensi.health/badge/arcade.svg)](https://opensi.health/status/arcade)
[![Nango status](https://opensi.health/badge/nango.svg)](https://opensi.health/status/nango)
[![Apify status](https://opensi.health/badge/apify.svg)](https://opensi.health/status/apify)
[![Zyte status](https://opensi.health/badge/zyte.svg)](https://opensi.health/status/zyte)
[![ScrapingBee status](https://opensi.health/badge/scrapingbee.svg)](https://opensi.health/status/scrapingbee)
[![Parallel status](https://opensi.health/badge/parallel.svg)](https://opensi.health/status/parallel)
[![Kernel status](https://opensi.health/badge/kernel.svg)](https://opensi.health/status/kernel)
[![turbopuffer status](https://opensi.health/badge/turbopuffer.svg)](https://opensi.health/status/turbopuffer)
[![Temporal status](https://opensi.health/badge/temporal.svg)](https://opensi.health/status/temporal)
[![Inngest status](https://opensi.health/badge/inngest.svg)](https://opensi.health/status/inngest)
[![Trigger.dev status](https://opensi.health/badge/trigger-dev.svg)](https://opensi.health/status/trigger-dev)
[![Confident AI status](https://opensi.health/badge/confident-ai.svg)](https://opensi.health/status/confident-ai)
[![SuperAnnotate status](https://opensi.health/badge/superannotate.svg)](https://opensi.health/status/superannotate)
[![You.com status](https://opensi.health/badge/you-com.svg)](https://opensi.health/status/you-com)
[![Voiceflow status](https://opensi.health/badge/voiceflow.svg)](https://opensi.health/status/voiceflow)
[![Botpress status](https://opensi.health/badge/botpress.svg)](https://opensi.health/status/botpress)
[![Browser Use status](https://opensi.health/badge/browser-use.svg)](https://opensi.health/status/browser-use)
[![Reducto status](https://opensi.health/badge/reducto.svg)](https://opensi.health/status/reducto)
[![Extend status](https://opensi.health/badge/extend.svg)](https://opensi.health/status/extend)
[![Mathpix status](https://opensi.health/badge/mathpix.svg)](https://opensi.health/status/mathpix)
[![Vellum status](https://opensi.health/badge/vellum.svg)](https://opensi.health/status/vellum)
[![Zep status](https://opensi.health/badge/zep.svg)](https://opensi.health/status/zep)
[![Vectara status](https://opensi.health/badge/vectara.svg)](https://opensi.health/status/vectara)
[![Skyvern status](https://opensi.health/badge/skyvern.svg)](https://opensi.health/status/skyvern)
[![HoneyHive status](https://opensi.health/badge/honeyhive.svg)](https://opensi.health/status/honeyhive)
[![Traceloop status](https://opensi.health/badge/traceloop.svg)](https://opensi.health/status/traceloop)
[![Encord status](https://opensi.health/badge/encord.svg)](https://opensi.health/status/encord)
[![Cresta status](https://opensi.health/badge/cresta.svg)](https://opensi.health/status/cresta)
[![Pylon status](https://opensi.health/badge/pylon.svg)](https://opensi.health/status/pylon)
[![Plain status](https://opensi.health/badge/plain.svg)](https://opensi.health/status/plain)

</details>

<details><summary><b>Cloud and data</b> (28)</summary>

[![AWS status](https://opensi.health/badge/aws.svg)](https://opensi.health/status/aws)
[![Microsoft Azure status](https://opensi.health/badge/azure.svg)](https://opensi.health/status/azure)
[![Google Cloud status](https://opensi.health/badge/google-cloud.svg)](https://opensi.health/status/google-cloud)
[![Cloudflare status](https://opensi.health/badge/cloudflare.svg)](https://opensi.health/status/cloudflare)
[![DigitalOcean status](https://opensi.health/badge/digitalocean.svg)](https://opensi.health/status/digitalocean)
[![Netlify status](https://opensi.health/badge/netlify.svg)](https://opensi.health/status/netlify)
[![Vercel status](https://opensi.health/badge/vercel.svg)](https://opensi.health/status/vercel)
[![Supabase status](https://opensi.health/badge/supabase.svg)](https://opensi.health/status/supabase)
[![Upstash status](https://opensi.health/badge/upstash.svg)](https://opensi.health/status/upstash)
[![Neon status](https://opensi.health/badge/neon.svg)](https://opensi.health/status/neon)
[![ZopDev status](https://opensi.health/badge/zopdev.svg)](https://opensi.health/status/zopdev)
[![Snowflake status](https://opensi.health/badge/snowflake.svg)](https://opensi.health/status/snowflake)
[![ClickHouse Cloud status](https://opensi.health/badge/clickhouse.svg)](https://opensi.health/status/clickhouse)
[![PlanetScale status](https://opensi.health/badge/planetscale.svg)](https://opensi.health/status/planetscale)
[![CockroachDB Cloud status](https://opensi.health/badge/cockroachdb.svg)](https://opensi.health/status/cockroachdb)
[![Aiven status](https://opensi.health/badge/aiven.svg)](https://opensi.health/status/aiven)
[![Convex status](https://opensi.health/badge/convex.svg)](https://opensi.health/status/convex)
[![Render status](https://opensi.health/badge/render.svg)](https://opensi.health/status/render)
[![Fly.io status](https://opensi.health/badge/fly-io.svg)](https://opensi.health/status/fly-io)
[![Northflank status](https://opensi.health/badge/northflank.svg)](https://opensi.health/status/northflank)
[![Clerk status](https://opensi.health/badge/clerk.svg)](https://opensi.health/status/clerk)
[![WorkOS status](https://opensi.health/badge/workos.svg)](https://opensi.health/status/workos)
[![Stytch status](https://opensi.health/badge/stytch.svg)](https://opensi.health/status/stytch)
[![ngrok status](https://opensi.health/badge/ngrok.svg)](https://opensi.health/status/ngrok)
[![Neo4j Aura status](https://opensi.health/badge/neo4j.svg)](https://opensi.health/status/neo4j)
[![Turso status](https://opensi.health/badge/turso.svg)](https://opensi.health/status/turso)
[![Deno Deploy status](https://opensi.health/badge/deno-deploy.svg)](https://opensi.health/status/deno-deploy)
[![Descope status](https://opensi.health/badge/descope.svg)](https://opensi.health/status/descope)

</details>

<details><summary><b>Other big services</b> (31)</summary>

[![Slack status](https://opensi.health/badge/slack.svg)](https://opensi.health/status/slack)
[![Gmail status](https://opensi.health/badge/gmail.svg)](https://opensi.health/status/gmail)
[![Zoom status](https://opensi.health/badge/zoom.svg)](https://opensi.health/status/zoom)
[![Reddit status](https://opensi.health/badge/reddit.svg)](https://opensi.health/status/reddit)
[![Wikipedia status](https://opensi.health/badge/wikipedia.svg)](https://opensi.health/status/wikipedia)
[![Discord status](https://opensi.health/badge/discord.svg)](https://opensi.health/status/discord)
[![Twitch status](https://opensi.health/badge/twitch.svg)](https://opensi.health/status/twitch)
[![Google Drive status](https://opensi.health/badge/google-drive.svg)](https://opensi.health/status/google-drive)
[![Google Meet status](https://opensi.health/badge/google-meet.svg)](https://opensi.health/status/google-meet)
[![Google Calendar status](https://opensi.health/badge/google-calendar.svg)](https://opensi.health/status/google-calendar)
[![Google Docs status](https://opensi.health/badge/google-docs.svg)](https://opensi.health/status/google-docs)
[![Jira status](https://opensi.health/badge/jira.svg)](https://opensi.health/status/jira)
[![Confluence status](https://opensi.health/badge/confluence.svg)](https://opensi.health/status/confluence)
[![Figma status](https://opensi.health/badge/figma.svg)](https://opensi.health/status/figma)
[![Docker status](https://opensi.health/badge/docker.svg)](https://opensi.health/status/docker)
[![npm status](https://opensi.health/badge/npm.svg)](https://opensi.health/status/npm)
[![Dropbox status](https://opensi.health/badge/dropbox.svg)](https://opensi.health/status/dropbox)
[![1Password status](https://opensi.health/badge/1password.svg)](https://opensi.health/status/1password)
[![HubSpot status](https://opensi.health/badge/hubspot.svg)](https://opensi.health/status/hubspot)
[![Sentry status](https://opensi.health/badge/sentry.svg)](https://opensi.health/status/sentry)
[![Webflow status](https://opensi.health/badge/webflow.svg)](https://opensi.health/status/webflow)
[![Wix status](https://opensi.health/badge/wix.svg)](https://opensi.health/status/wix)
[![Squarespace status](https://opensi.health/badge/squarespace.svg)](https://opensi.health/status/squarespace)
[![Typeform status](https://opensi.health/badge/typeform.svg)](https://opensi.health/status/typeform)
[![Postman status](https://opensi.health/badge/postman.svg)](https://opensi.health/status/postman)
[![CircleCI status](https://opensi.health/badge/circleci.svg)](https://opensi.health/status/circleci)
[![New Relic status](https://opensi.health/badge/new-relic.svg)](https://opensi.health/status/new-relic)
[![Duolingo status](https://opensi.health/badge/duolingo.svg)](https://opensi.health/status/duolingo)
[![Strava status](https://opensi.health/badge/strava.svg)](https://opensi.health/status/strava)
[![Epic Games status](https://opensi.health/badge/epic-games.svg)](https://opensi.health/status/epic-games)
[![Canvas LMS status](https://opensi.health/badge/canvas-lms.svg)](https://opensi.health/status/canvas-lms)

</details>

## Architecture

```
catalog/*.yaml, configs/cost.yaml   (embedded; overridable from CONFIG_DIR)
        │
Scheduler (cron, every minute)     → worker pool → Probers ──real calls──► provider APIs, status pages
                                                       │ results
                                                       ▼
                                Engine (in-memory windows, rules, fusion, every 10 s)
                                 │                 │                     │
                     Batch writer (1/min)   Snapshot (atomic)   Incidents + alerts
                                 │                 │                     │
                              MySQL 8       Web + API handlers    email / Slack / webhook
```

- **The live path never reads MySQL.** Probes feed in-memory ring buffers; the
  engine publishes an immutable snapshot every 10 seconds; handlers read it.
- **MySQL holds history and accounts.** One multi-row batch a minute; read at
  boot to rebuild history and baselines.
- **`ROLE=probe`** runs only the scheduler and probers and posts results to
  the main instance's signed `/internal/ingest`. That is how a region is added.

| Package | What it does |
|---|---|
| `cmd/opensi` | wiring, crons, `seed` and `migrate` commands |
| `internal/catalog`, `internal/config` | YAML → services and monitors; validation; hot reload |
| `internal/probe`, `internal/probe/kinds/*` | the `Prober` interface and one package per kind |
| `internal/probe/sim` | generated results for local development |
| `internal/sched` | per-minute dispatch, slots and jitter, cost guard, adaptive bursts |
| `internal/engine` | ring buffers, status rules, fusion, history, snapshot |
| `internal/incident` | open / update / resolve, lead time |
| `internal/store` | every SQL statement; batch writer; partitions |
| `internal/web`, `internal/api` | pages, badges, share images, sitemap; `/api/v1` |
| `internal/account`, `internal/notify` | auth, teams, entitlements, billing; alert rules and delivery |
| `internal/drift` | eval set, deterministic graders, runner |

## Local setup

Needs Go 1.27.5 or later and MySQL 8 (the compose file provides one).

```sh
cp configs/.env.example configs/.env     # set DB_USER=root DB_PASSWORD=opensi DB_HOST=localhost
make dev
```

`make dev` starts MySQL, applies migrations, seeds 90 days of sample history,
builds the stylesheet with the standalone Tailwind CLI (downloaded once, no
Node) and starts the server with `SIMULATE=true`. Every page renders with
zero API keys and no network. Generated data is labelled "Sample data".

| Command | What it does |
|---|---|
| `make dev` | all of the above |
| `make run` | the server only, real probes, no simulation |
| `make seed` | sample history (`./bin/opensi seed -force=true` to regenerate, `-days=30` for less) |
| `make test` / `make lint` | `go test ./...` / `go vet` + `staticcheck` |
| `make itest` | the integration tests: real MySQL, real processes (see below) |
| `make css` | rebuild `web/static/app.css` |

To see real measurements, put one key in `configs/.env`, for example
`OPENROUTER_API_KEY=…`. Measured data for the models configured through
OpenRouter appears within a minute; services without a key show "Not
monitored" while their official page and user reports keep working.

Sign-in, alerts, the weekly email and the plan buttons are always shown. Until
what they need is configured (`RESEND_API_KEY` or `GOOGLE_CLIENT_ID` for
sign-in, a mail sender and `SESSION_SECRET` for the weekly email, a payment
provider with a price for a plan) each says "coming soon" and takes an address
for its waitlist; the log states the capability set once at start and `/admin`
shows it. Mail goes from `EMAIL_FROM`, or from `alerts@` the domain of
`BASE_URL` when that is unset; the mail service must have verified that
domain. A sender on a local name (`localhost`, an IP address, `.local`) turns
mail off with an error in the log, since every mail would be refused. Set
`MODE=dev` to have them all live
locally: with no `RESEND_API_KEY` the magic link is written to the server log. `MODE=dev` also simulates monitors that have no key. Outside dev mode the log never carries a mail body, a full address or a link token. Put your address in `ADMIN_EMAILS` to see `/admin`.

### Integration tests

`make test` is hermetic: MySQL is mocked and nothing is started. `make itest`
(`bash scripts/itest.sh`) is the other half and needs the MySQL that `DB_*` in
`configs/.env` points at. It takes about five minutes.

| Part | What runs |
|---|---|
| `internal/store/*_integration_test.go` | every statement of the store on real tables, after the real migrations: column types and truncation, time zones, upserts and duplicates, day partitions, races |
| `cmd/opensi/journeys_*` | a person's way through the site, over HTTP: sign-in, alerts, an incident on every channel, a team, billing. Every other server is a fake on this machine |
| `itest/` | the built binary as real processes: boot, SIGTERM and restart, a stop inside the first minute, a main and a probe instance, SIGHUP reload, the cron jobs over three minutes |

All are behind the `integration` build tag, so `go test ./...` never sees
them. The script creates databases named `opensi_it_<pid>_<n>` and drops them
when it ends, whatever the outcome; it touches no other database. Every
process is started with `env -i` from an empty directory, with `MODE=dev`, no
provider key and free ports, so neither `configs/.env` nor the calling shell
reaches it and nothing leaves the machine. Arguments go to `go test`:

```sh
bash scripts/itest.sh -run 'TestIT(Partitions|Rollups)'   # two store tests
bash scripts/itest.sh -run TestBootStopRestart             # one process test
bash scripts/itest.sh -run TestJourney                     # the journeys, about a minute
```

A test that ends as `SKIP` with `DEFECT (reproduced on MySQL)` has reproduced a
known defect that needs a migration or a change outside the store; it starts
asserting the right behaviour once the defect is gone.

## Adding a service (YAML only)

Add an entry to a file in `catalog/` (or to `$CONFIG_DIR/catalog/*.yaml` on a
running instance, then press **Reload config** on `/admin` or send `SIGHUP`):

```yaml
- slug: example
  name: Example AI
  short: Example            # the name people type into "is X down"
  category: llm-api         # llm-api | gateway | inference | coding | app | media | agents | infra
  # label: Model maker      # the word its row shows, where the category’s own does not fit
  aliases: [example-ai]     # extra /is-<alias>-down pages
  # platform: true          # category coding only: a developer platform that runs no
  #                         # model (GitHub); infra and agents services always are one
  hide_comparisons: false   # true if the provider's terms forbid published benchmarks
  official: { format: statuspage, url: "https://status.example.com/api/v2/summary.json", page: "https://status.example.com" }
  http: [{ url: "https://example.com/", expect: "Example" }]
  intervals: { flagship: 10m }          # optional per-service overrides
  monitors:
    - kind: llm.openai
      base_url: https://api.example.com/v1
      key_env: EXAMPLE_API_KEY          # missing key = no measured data (hidden until there is some), never an error
      models:
        - { id: example-small, tier: cheap }          # tier: cheap, standard or flagship
        - { id: example-large, tier: flagship, max_tokens: 64 }
        - { id: example-daily, tier: cheap, every: 24h }  # optional: this model's own interval
```

`called: [Name, ...]` lists the names a status page may use for the service
when it blames an incident on it; without it, the service's `name`.
`spoken: [Name, ...]` lists other names the service's own page gives the whole
of it ("Hub down"). They only read a feed's titles; no cause is found by them.

`official.format` is the kind of status page: `statuspage` (Atlassian),
`incidentio`, `instatus`, `betterstack` (its `/index.json`), `rss` (RSS or
Atom), `gworkspace` (Google's Workspace dashboard, with
`#component=<product id>`), `gcloud` (Google Cloud's `incidents.json`, read for
the whole cloud), `awshealth` (AWS Health's `/public/currentevents`) or
`rhealth`. A `statuspage`, `incidentio` or `rss` page of a whole platform takes
`whole: true`. A `statuspage` or `incidentio` page read whole can leave
components out with `exclude_components: [name, ...]`. A feed whose entries never say when an
incident ends takes `feed_never_ends: true`: no status and no incident are read from it, and the
service says why. Before adding a source, read it live
through the prober:

```sh
OPENSI_LIVE_CATALOG=1 go test ./internal/probe/kinds/official -run Live -v
```

Validation runs at boot and on every reload: unknown kind, duplicate slug or
alias, bad URL, interval under 30 seconds. **A reload that fails keeps the
running config** and shows why on `/admin`.

`go run ./cmd/finder` looks for the status pages of companies in
`data/finder/names.csv` that the catalog does not have. It runs weekly in
GitHub Actions and leaves what it finds on the `finder/results` branch, for a
person to check and add. It opens no pull request and merges nothing. A company
to leave alone goes in `data/finder/declined.csv`.

## Adding a kind

1. Create `internal/probe/kinds/<name>/` with a type that implements
   `probe.Prober` (`Kind()` and `Probe(ctx, *catalog.Monitor) probe.Result`).
2. Register it: `func init() { probe.Register("llm.<name>", New) }`.
3. Blank-import the package in `internal/probe/kinds/all/all.go`.
4. Follow the rules in `internal/probe/probe.go`: 30-second timeout, no
   retries, time the first content token, pass only if the reply contains
   `OK`, use the shared `probe.Client`, never put a key in a URL.

## Links between services

Three files in `catalog/` are not lists of services. Each is read by name, and
a file of the same name in `$CONFIG_DIR/catalog/` replaces it.

| File | What it lists |
|---|---|
| `links.yaml` | which service uses which: `service`, `uses`, `kind`, `strength` (`whole`, `part` or `one-of-several`), `part`, `region`, `seen_in`, `source`, `said_by` (`service`, `upstream` or `partner`), `dated`, `checked`, `quote`, `can` (the source shows only that it can be used), `note` (one sentence of our own beside the quote) |
| `suppliers.yaml` | providers whose status we cannot read: `slug`, `name`, `called`, `why_no_status` |
| `past.yaml` | past incidents in which a provider was named |

A link with no source, quote or checked date, or one that names an unknown
service, stops the boot. A link is due for a check after 90 days (a model
provider) or 180 days (any other), and is no longer shown after twice that.
`/admin` lists the links that are due, the causes status pages have named,
each with a Hide button, and named providers with no link.

## Cost profiles

`configs/cost.yaml` (override with `$CONFIG_DIR/cost.yaml`):

```yaml
cost:
  profile: lean            # lean | standard | full
  daily_budget_usd: 0.0048
  max_call_usd: 0.00001    # the most one call may cost
```

- **Per-service overrides** in the catalog (`intervals:`) beat the profile.
- **Adaptive bursts:** a failed check, an official incident or a spike in user
  reports makes that service's inference run at the burst interval (every
  minute as shipped) until `calm_after` (30 minutes as shipped) passes without
  a new trigger. It is paid from what the regular calls of the day leave: when
  that is used up, they go on at their own interval.
- **Cost guard:** at 80% of the daily budget inference intervals double; at
  100% only liveness and official checks run until midnight UTC. Spend is
  counted from the usage each provider reports, at the `prices` in the same
  file, and no call starts unless the most it can cost still fits the day.
- **The shipped budget is small, on purpose.** It holds a day of Claude Haiku
  5.5 at one small call every 5 minutes, which is what the catalog gives it
  (`every: 5m`): at most 8 cents in a month of 31 days at the price in
  `cost.yaml`. With closer looks while something is wrong a month can't pass 15
  cents. No other model is called, because one call may cost no more than
  `max_call_usd`. To call others, raise both limits in your own `cost.yaml`
  **and** add a price for each model: a model without one is charged a price
  above any we know. A budget of `0` makes no model call. Each `ROLE=probe`
  instance has a budget of its own.
- **One miss is no outage.** One failed or slow call changes no status. It is
  looked at again within a minute or two, and two in a row show a problem. Where
  only one of a provider's models is called, the pages name it, and its failure
  alone never shows the provider as fully out.
- **One instance's own rates:** `PROBE_INTERVALS` sets how often one
  provider's checks run on this instance, without a change to the catalog:
  `PROBE_INTERVALS=anthropic.inference=24h,anthropic.flagship=off`. Each
  entry is `<service>.<check>=<every>`; the check is `liveness`, `inference`
  (the cheap models), `flagship`, `official` or `http`; the value is a
  duration or `off`. A value that cannot be read stops the start.
- **A check set to an hour or more** is one that costs money per call. It is
  never burst, and after a failed call it is tried
  again after 5, 15 and 60 minutes and then waits for its next regular call:
  at most 4 calls in a day for a check set to `24h`.
- **Hot reload:** change the file, press Reload config (or `SIGHUP`); the
  scheduler applies it at the next minute. No restart.

## Configuration

Everything is in `configs/.env.example`. The ones that matter first:

| Variable | Purpose |
|---|---|
| `DB_*` | MySQL connection (`DB_DIALECT=mysql`). `DB_CHARSET` defaults to `utf8mb4`, as the tables are; set it in the environment to change it |
| `BASE_URL` | public URL, used in canonical links, emails and badges |
| `CONFIG_DIR` | directory whose `cost.yaml` and `catalog/*.yaml` override the embedded ones |
| `SESSION_SECRET`, `ENCRYPTION_KEY` | newsletter tokens; AES-256-GCM key for customer credentials: 64 hex characters, 32 bytes in base64, or a passphrase of at least 32 characters (with at least 10 different characters) that the key is derived from with HKDF-SHA256, so a password manager on a phone can make it. Unset or too weak, storing credentials is off. After `SESSION_SECRET` changes, the unsubscribe link in a weekly email sent to an address subscribed before the change does not work until that address turns the weekly email off and on again in its account |
| `SLACK_CLIENT_ID`, `SLACK_CLIENT_SECRET`, `DISCORD_CLIENT_ID`, `DISCORD_CLIENT_SECRET` | let people pick a channel on Slack's or Discord's own page instead of pasting a webhook address. Each pair is an app of yours there: Slack with the scope `incoming-webhook` and the redirect `BASE_URL/connect/slack/callback`, Discord with the redirect `BASE_URL/connect/discord/callback`. Without a pair, that one asks for an address. Both need `ENCRYPTION_KEY` |
| `ADMIN_EMAILS` | comma-separated allow list for `/admin` and `/admin/audit`, `/admin/waitlist`, `/admin/free-pro`, `/admin/usage`, `/admin/owners` and `/admin/digest`; they are emailed when a service’s owner sends a correction, and once a day at most when an app that people added waits for them |
| `WEEKLY_EMAIL_AT` | when the weekly email goes out: a weekday and a UTC time, default `Mon 09:00`. It is sent to those who turned it on in their account or confirmed their address on `/weekly`, once a week each, only when a mail sender is configured, `SESSION_SECRET` is set (every mail carries an unsubscribe link) and `MODE` is not `dev`. Of the 70 emails a day that alerts and the weekly email send at most, it uses no more than half |
| `FREE_PRO_LIMIT` | how many accounts can have Pro for free at a time, given on `/admin/free-pro` with a last day (default 10; `0` gives none), until an admin sets another number on that page |
| `PRO_PRICE_USD`, `PRO_PRICE_YEAR_USD` | the full price of Pro for a month and for a year, in whole dollars before tax (default 9 and 79). Below the lowest price that is set on `/admin/offers` the lowest price counts. They have to be the prices of the two products at Dodo Payments: checkout compares them. An offer takes something off for a time, on `/admin/offers` |
| `AUDIT_RETENTION_DAYS` | days an audit-log row is kept (default 365; `0` keeps rows forever). The daily retention job removes older rows in batches; a row that says someone left a team stays while the team has an email channel to them |
| `CLIENT_IP_HEADER` | the header in which a proxy puts the visitor's address: `CF-Connecting-IP` behind Cloudflare, `X-Forwarded-For` behind most others; empty with no proxy. Set it only when the server is reached through that proxy alone |
| `CLIENT_IP_HOPS` | for a header that holds a list, like `X-Forwarded-For`: the visitor's place in it, counted from the right. That is how many addresses your own proxies add: usually one each, but some add two and a TCP load balancer adds none. Empty is 1. `/admin/config` lists what each value gives for your own request, so read it off there |
| `SITES_PUBLIC` | `on` lets anyone add an app at `/add`: it gets a public page at `/site/{host}` and a badge. Off by default. It needs `SESSION_SECRET`, and `ADMIN_EMAILS` for the few names and reports that need a person, `/admin/sites`. The limits count by the visitor's address, so see on `/admin/config` first that the server reads your own |
| `SITES_MAX` | how many public pages are kept at most, 1000 when empty |
| `SITES_PRIVATE` | `on` lets a team add websites and endpoints of its own, which only that team sees, on the page and from an AI app (`/watch`, `/ai`, and a sign-in at `/mcp`, which needs `SESSION_SECRET`). Off by default |
| `AGENT_SIGNUP` | `on` lets an agent open an account by itself at `/mcp` when nobody is there to sign in (the tool `create_account`). Off by default. It needs `SITES_PRIVATE=on`, `SESSION_SECRET` and `ENCRYPTION_KEY`. Its limits count by the visitor's address, so see on `/admin/config` first that the server reads your own |
| `AI_CHAT` | `on` puts the visitor chat, a box for a question, on the home page and in Error help. An AI picks the answer from our pages and readings, and can pick the wrong one; it writes nothing a visitor reads. Questions go to Anthropic through ZopDev’s AI gateway and are not stored. Off by default. It needs `AI_GATEWAY_KEY` and sign-in, and shows itself only while the gateway answers and the day's budget lasts. Only questions about services, errors and this site are answered. Its limits count by the visitor's address, so see on `/admin/config` first that the server reads your own |
| `AI_GATEWAY_KEY`, `AI_GATEWAY_URL` | the inference key and the address of an AI gateway that takes `POST /chat/completions` in OpenAI's format. The address is ZopDev's when empty |
| `AI_CHAT_MODEL`, `AI_CHAT_DAILY_USD` | the model, `claude-haiku-5-5` when empty, which needs a price in `configs/cost.yaml`; and the most a UTC day of the chat can cost, 1 when empty. The checks of the providers have a budget of their own |
| `AI_CHAT_GUEST_QUESTIONS`, `AI_CHAT_FREE_QUESTIONS`, `AI_CHAT_PRO_QUESTIONS` | how many questions a browser has before the sign-in, 1 when empty, and how many a Free account and one on Pro have each UTC day, 10 and 100. The last fifth of the day's budget is for Pro |
| `ROLE`, `REGION`, `MAIN_URL`, `INGEST_SECRET` | extra probe regions |
| `*_API_KEY` | provider keys; every one is optional |

### Turning on ads

Set `ADS_PROVIDER` and `ADS_ID`. A clearly marked sponsor slot is then
rendered on the home, status and "is it down" pages (the `ad` template in
`web/templates/partials.html` is where the provider's tag goes). Teams on a
paid plan never see it. `NEWSLETTER_SPONSOR` names the digest sponsor.

### Maker and contact

Set `MAKER_NAME` and `CONTACT_EMAIL`. The footer, the about page and the
privacy page then say who makes this instance and where to write. Set both
or neither.

`CONTACT_EMAIL` also gets a copy of what visitors send through "Talk to us"
(`/contact`), and of reports about billing, an account or security: at most 10
emails a day, and only where mail is sent (`RESEND_API_KEY`). Answer such an
email and it goes to the visitor. All of it is on `/admin/issues`.

Operators can also answer from there, and write to people on a waitlist, on
`/admin/write`. Those emails leave from `EMAIL_FROM`, and what people answer
goes to `CONTACT_EMAIL`. Nothing is sent from that page while it is empty.

Set `HOSTED_BY` to the company that hosts the instance (for example
"ZopCloud"). The privacy page then names it, beside the email service when
mail is sent (Resend). If it is a service in the catalog that has a logo (not one
of the other big services), by its slug or an alias, its tower also keeps a place in the city on the home page, and
the note under the city says that it hosts the site.

A host that stops an instance after a spell with no traffic (scale to zero)
also stops its checks, and its next visitor waits for a start. `KEEP_WARM=5m`
has the instance ask its own `BASE_URL` for `/.well-known/alive` every five
minutes, which the host counts as traffic. Set it shorter than the host's
idle window. It is off unless set; a value under a minute is refused.

### Selling the paid plans

Set `SELLER` (who sells, for example "Ada Example, an individual in India"),
with `MAKER_NAME` and `CONTACT_EMAIL`. The footer then links the refund and
cancellation policy at `/refund`, the terms and privacy pages say how a
purchase is paid, and the pricing page shows the free plan and Pro, the one
paid plan sold ($9 a month, or $79 a year, unless `PRO_PRICE_USD` and
`PRO_PRICE_YEAR_USD` say more), even before checkout opens,
with one line that says nobody can be charged yet. Its 14-day free trial is
shown once checkout is open. A payment
provider checks these pages before it lets the site take a payment.

Payments go through Dodo Payments with `DODO_MODE` (`test` or `live`),
`DODO_API_KEY`, `DODO_WEBHOOK_SECRET`, `DODO_PRODUCT_PRO_MONTHLY` and
`DODO_PRODUCT_PRO_YEARLY`; point Dodo's webhook at `<BASE_URL>/webhooks/dodo`.
Test mode is for operators on `ADMIN_EMAILS` only: they can buy Pro with a test
card at `/app/billing/checkout?provider=dodo&plan=pro` (add `&period=year` for
the yearly plan) while visitors still read that checkout is not open. With
`DODO_MODE=live` checkout opens to everyone.

Up to three companies at a time can pay for a lit sign with their logo in the
city on the home page, at `/sponsor`. It is there once `DODO_PRODUCT_SPONSOR` names a
one-time product at Dodo Payments with "Pay what you want" on, tax not included,
and the webhook also sends `payment.succeeded`, `refund.succeeded` and
`refund.failed`. Nobody has to say yes: the site checks the sponsor's website,
logo and right to speak for it, and refunds go out by themselves. Each sign that
goes up is reported to `CONTACT_EMAIL`, and `/admin/sponsors` takes it down. The
prices and the switch for all of it are there too.

### Launch day

Set `LAUNCH_URL` to the https address of the launch listing. Every page then
carries one strip that links to it. Clear it to remove the strip.

### Logos

Services show their makers' logos. Set `LOGOS_OFF` to take one down without a
new build: names with commas between them (`LOGOS_OFF=openai,openai-codex`),
or `all`. Those show two letters again, and the picture itself is no longer
served. See [`docs/LOGOS.md`](docs/LOGOS.md).

### Storage

Set `S3_BUCKET_NAME`, `S3_REGION`, `S3_ACCESS_KEY_ID` and
`S3_SECRET_ACCESS_KEY` to give admins `/admin/storage`: a button that writes a
small test file to the bucket, reads it back and deletes it, and says which
step failed. The key needs `s3:PutObject`, `s3:GetObject` and
`s3:DeleteObject`. Nothing else uses the bucket yet.
A bucket that keeps old versions keeps one of each test file.

### Analytics

Set `AHREFS_KEY` to an Ahrefs Web Analytics site key to load its script on
every page. Empty means no script.

Set `INDEXNOW_KEY` (8 to 128 hexadecimal characters) to tell Bing and the
other IndexNow engines which pages exist: the site serves the key at
`/<key>.txt` and submits the sitemap's addresses after a start and once a day.

Set `OPENAI_APPS_CHALLENGE` to the token OpenAI's plugin directory gives you to
show it at `/.well-known/openai-apps-challenge`, and `MCP_REGISTRY_AUTH` to the
public key line of the MCP Registry for `/.well-known/mcp-registry-auth`.

Set `GOOGLE_TAG_ID` to a Google Analytics 4 tag ID (`G-...`) to load Google's
tag on every page. It sets cookies, and the privacy page says so.

Set `POSTHOG_KEY` (and `POSTHOG_HOST`, default US cloud) to load PostHog and
send product events. Empty key: no script, no events. A new account sends
`user_signed_up` once, before its first `user_signed_in`. A browser driven by
a program sends nothing: pages do not load PostHog when `navigator.webdriver`
is set, and the server drops events from a headless or automation
User-Agent. To keep a release walk out of the figures, run it headless, or
add `opensi-walk` to the browser's User-Agent.

## Deployment

A release is made by CI, never by hand. To make one, merge a pull request
that adds a `## vX.Y.Z (date)` section to the top of `CHANGELOG.md`.

On that push to `main`, the `release` workflow sees a version with no GitHub
Release yet. If `ci` and `release-check` passed in the pull request on
exactly the code that was merged, their result stands and only the browser
smoke tests run once more, with the sample data of that hour; otherwise it runs
everything `ci` checks and the full release-check suite (MySQL integration
tests and migrations, browser smoke tests). Only when the checks are green does it tag the commit `vX.Y.Z`, push
`ghcr.io/opensi-health/opensi-health:vX.Y.Z` and `:latest`, and publish the
GitHub Release with that section of the changelog and the image's digest.
A push whose newest version is already released does nothing.
`scripts/release-check.sh` runs the same checks on a developer machine.

```sh
docker pull ghcr.io/opensi-health/opensi-health:latest
docker build -t opensi .
docker run -p 8000:8000 --env-file configs/.env opensi
```

The image is multi-stage: Tailwind is built during the build, and the final
image is distroless with the static binary only (catalog, templates and
assets are embedded).

Intended shape: one small VM (1 vCPU, 2 GB) with MySQL on it, a nightly
`mysqldump` to object storage, Cloudflare in front (`CLIENT_IP_HEADER=CF-Connecting-IP`).
Run `opensi migrate` on deploy; the server also applies migrations at start.

Health: `/.well-known/health` and `/.well-known/alive`. Metrics (Prometheus)
on `METRICS_PORT`: `opensi_probes_total`, `opensi_probe_errors_total`,
`opensi_dispatch_lag_seconds`, `opensi_snapshot_age_seconds`,
`opensi_spend_today_usd`.

Add a region with the same image:

```sh
ROLE=probe REGION=fra MAIN_URL=https://opensi.health INGEST_SECRET=… OPENROUTER_API_KEY=… opensi
```

## Decisions

Assumptions, unverified model IDs and status-page URLs, and notes on provider
terms are in [`docs/DECISIONS.md`](docs/DECISIONS.md).

Independent measurements. Not affiliated with any provider. Names and
marks belong to their owners.

## Contributing

Adding a service is a YAML change. See [`CONTRIBUTING.md`](CONTRIBUTING.md).

## Licence

Copyright (c) 2026 Aryan Mehrotra (OpenSI Health)

Open source under the [GNU Affero General Public License, version 3
only](LICENSE) (AGPL-3.0-only). You can use it, change it and host it, also
in a business. When you pass on a copy, or let others use a changed version
over a network, you have to offer them its source code under the same
licence. The site links to its source at the foot of each page: in a changed
version, let `RepoURL` in `internal/web/web.go` name your own.

To use it without these terms you need a commercial licence: contact
[aryan@opensi.health](mailto:aryan@opensi.health).

The logos in `web/static/logos` are not part of it: they are trademarks of
their owners, and no licence to use them is given here. See
[`docs/LOGOS.md`](docs/LOGOS.md).

The fonts and icons made by others keep their own licences: see
[THIRD-PARTY-NOTICES.md](THIRD-PARTY-NOTICES.md).

Releases up to and including v0.1.5 were published under the MIT licence
and stay under it. v0.1.6 to v0.1.59 are under PolyForm Noncommercial 1.0.0.
From v0.1.60 on, releases are under AGPL-3.0-only.
