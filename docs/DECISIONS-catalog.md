# Catalog and prober decisions

Everything in `catalog/*.yaml` and `internal/probe/kinds/` that rests on a
choice, a check or a guess. Checks were made on **2026-10-04**. Nothing here
was probed with a real API key: no inference call has been made against any
provider, so every model ID is "listed by the vendor", never "answered OK".

## 1. Open risks (read these first)

| # | Risk | Effect | Where the fix lives |
|---|------|--------|---------------------|
| 1 | `probe.MaxTokens = 5` against reasoning models. GPT-6, Claude Opus 5.5 (adaptive thinking, always on), Gemini 3.x, DeepSeek V4, Grok 4.x, Qwen 3.8 Max, Kimi K3, gpt-oss and Sonar Pro may spend the whole budget thinking and return no text. | The probe reports `bad_response` for a healthy provider. Not measured: no key was available. | Contract: a per-model `max_tokens` (or a larger default), then confirm each flagship with a real key. |
| 2 | Perplexity has no models list. `GET https://api.perplexity.ai/models` returned 404. | The `perplexity-api` liveness monitor fails on every run. | Contract: a way to switch liveness off per monitor spec. |
| 3 | Claude Haiku 4.5 is listed as retiring "not sooner than October 15, 2026". | The Anthropic, OpenRouter and Vercel cheap rows may need a new model within weeks. | Catalog edit when Anthropic names the successor. |
| 4 | xAI answers an invalid key with HTTP 400, not 401 (seen on `GET /v1/models`). | Was: a revoked `XAI_API_KEY` is classed `bad_response` (counts against xAI) and not `auth_error` (ours). Since 2026-10-05 a 4xx whose body is an error about the key is read as `auth_error` on the liveness path too (`kit.Live`, `kit.Account`). The body shape is from memory and unverified: if xAI's wording has no "API key" in it, the old effect stands. | `kit.Account`; see section 7. |
| 5 | 20 inference monitors run on the one OpenRouter key. | Spend and the per-host gate (2 in flight) are concentrated on one host. | Cost profile / intervals. |
| 6 | Perplexity Sonar bills a per-request fee on top of tokens. | The token-based spend guard under-counts Perplexity. | Cost profile. |

## 2. Prober decisions

| Kind | Decision | Why |
|------|----------|-----|
| all | Inference streams are cancelled before `release()` is called. | `release()` drains up to 4 KiB of the body; on a stream that is still generating that would hold the host slot until the 30 s deadline. |
| all | A reply that already contained `OK` is a pass even if the stream then breaks. | The provider did answer; the cut is ours (we stop reading at 5 frames). |
| all | `User-Agent: opensi-health/1.0 (+status probe)` on every request. | Lets a vendor identify and, if they wish, block or allow the probe. |
| `llm.openai` | For `api.openai.com`, `*.openai.azure.com`, `*.cognitiveservices.azure.com` and any `base_url_env` monitor the body uses `max_completion_tokens` and leaves `temperature` out. Everyone else gets `max_tokens: 5, temperature: 0` as specified. | OpenAI's reasoning models reject `max_tokens` and a non-default temperature. From memory of the GPT-5 generation; **not re-verified for GPT-6**. |
| `llm.openai` | A `base_url_env` value with no path gets `/openai/v1` appended (Azure's v1 API); a value that already has a path is used as written. | `AZURE_OPENAI_ENDPOINT` is conventionally the bare resource URL. **Unverified** against a live Azure resource. |
| `llm.openai` | `auth: query` sends `?key=`. | The catalog schema allows it. It is the one style that puts a key in a URL; no catalog entry uses it. |
| `llm.anthropic` | No `temperature` in the request. | Current Claude models reject non-default sampling parameters (memory, not re-verified). |
| `llm.gemini` | Key in `x-goog-api-key`; no `temperature`; thought parts are not counted as reply text. | Keeps the key out of URLs and logs. |
| `llm.bedrock` | Liveness is a signed `GET /foundation-models` on `bedrock.<region>.amazonaws.com` (ListFoundationModels). | Bedrock has no free or unauthenticated runtime call. This is the cheapest signed request that proves the regional API answers. It needs `bedrock:ListFoundationModels`; without it the result is `auth_error`, which is "ours" and is left out of success rates. It checks the control plane, not the runtime. |
| `llm.bedrock` | Region falls back to `us-east-1` when the region variable is empty. | A missing region should not be a crash; the official feed is also the us-east-1 one. |
| `llm.bedrock` | SigV4 signs `host`, `content-type` and every `x-amz-*` header; no `x-amz-content-sha256`. Path segments are encoded twice. | Checked against two vectors of the AWS SigV4 test suite (`get-vanilla`, `get-vanilla-query-order-key-case`) and by re-signing on the test server. Never run against real AWS. |
| `llm.bedrock` | In-stream exceptions map to classes: throttling → `rate_limited`, internal/model-stream/unavailable → `server_error`, model timeout → `timeout`, others → `bad_response`. | The HTTP status is already 200 when they arrive. |
| `official` | `statuspage` and `incidentio` share one parser. It accepts Atlassian `summary.json`, incident.io's compatible copy (no `incidents` key when none are open) and incident.io's own `/api/v1/summary`. | Both compatible shapes were fetched live. The native shape was only seen empty; the field names for an open incident (`current_worst_impact`, `created_at`) are **from memory**. |
| `official` | A `#component=<name>` fragment on the URL narrows a shared page to one component. Unknown component → state `unknown`. | GitHub, Cloudflare and Vercel put many products on one page; on 2026-10-04 Cloudflare's page said "Minor Service Outage" while its AI Gateway component was operational. The fragment is never sent to the server. This wants to become a real `component:` field. |
| `official` | `components: [..]` on `official:` is an allow-list of the page's components that are the service (statuspage and incidentio only). The state is then the worst of those components and of the open incidents that count; an incident that names components, none on the list, is reported apart as another product's and is listed as "Other <owner> product", never counted (I20). An incident that names no component counts. A list naming no component the page has is not used. Names match ignoring case. | Anthropic's page covers Claude Code, the Microsoft 365 add-in and the apps' purchases as well as the API and claude.ai; their incidents were shown as Anthropic degraded. The URL is unchanged, so the monitor ID and its history are kept. Not combined with `#component=`, which already narrows to one component. |
| `official` | `per_model_incidents: true` on `official:` is for a page that files an incident per model. An open incident whose title names one model (the words after its last " for " or " on ", holding a digit and not the word "model") makes the state degraded at most, while every open incident is one model's; the incident is shown with the model's name (I21). For a feed or Instatus, which give only the latest incident, the rule applies to that one. | Fireworks posted "Service Degradation for DeepSeek V4.1 Flash 1017 Flex" and the whole provider showed degraded or worse. Only Fireworks is flagged: the per-model titles of the others (Together, Groq, fal) were not checked. The title rule is a heuristic; a title it cannot read is not capped. |
| `official` | `rss` reads RSS 2.0 and Atom. State comes from the newest entry: closed if the title says resolved/operational/completed or the body uses a closing phrase; otherwise open. An open entry older than 7 days (24 h for maintenance) is treated as closed. | A feed is a history, not a state. The age limit stops a vendor that never posts a closing entry from showing an incident forever. The limits are a judgement call. |
| `official` | Feed incident start = oldest entry sharing the newest entry's link. | BetterStack posts one entry per update. |
| `official` | `betterstack` reads a Better Stack page's `/index.json` (2026-12-22): the page's `aggregate_state` is the state, the newest status report that is not `resolved` is the incident. `downtime` is a partial outage unless every part is down. | Better Stack's RSS closes an incident only in prose ("operations have resumed", "back on for all organizations"). On 2026-12-22 the `rss` reader showed Modal and Relevance AI in major outage for incidents their pages had resolved days before; the JSON said `resolved`. |
| `official` | `gworkspace` reads Google's Workspace dashboard `incidents.json` for one product, named by its id in `#component=<id>`, never by name. An incident is open while it has no `end` and its latest update is not `AVAILABLE`. `status_impact` gives the state: `SERVICE_OUTAGE` major, `SERVICE_DISRUPTION` partial, anything else degraded. The title is the first line of `external_desc` after its "Title"/"Summary" heading. | The list covers every Workspace product; "Gemini Admin Console" holds the word Gemini and is another product. Field names fetched live on 2026-12-22. |
| `official` | `gcloud` reads Google Cloud's `incidents.json` (the shape of the Workspace one) for the whole cloud, so it takes no `#component`. Per open incident: `SERVICE_OUTAGE` on 10 or more products is major; any other `SERVICE_OUTAGE`, or `SERVICE_DISRUPTION` on 5 or more, partial; anything else degraded. The worst open incident is the state, the latest-begun one the title, which names up to three products and three places. Long-running ones are each followed as an incident of its own, with its own title and start. | The list covers every product and region: a problem in one of them must not read as Google Cloud being down. The thresholds are a judgement call. |
| `official` | `awshealth` reads AWS Health's `/public/currentevents` (UTF-16 with a byte order mark; UTF-8 is taken too). Every listed event is current unless it, or its newest log entry, has status 0. Status 3 in 10 or more regions is major; in 3 or more, or in "Global", partial; any other open event degraded. The title names the service and region of the most recently started event and counts the rest. Long-running events are not counted into one title: each is an incident of its own, with its own title and start (the feed's `date`, seconds since 1970, so UTC). | AWS listed disruptions in UAE and Bahrain that had been open since March 2026: two regions, not an AWS outage. The thresholds are a judgement call. |
| `official` | `whole: true` on `official:` marks the page of a whole platform (statuspage, incidentio or rss; never narrowed to components). On a summary page the state is the page's indicator (major only when it says critical), an incident's title is opened by the components it lists unless its name already holds the first, and a running maintenance window does not change the state. On a feed, whose state is read from words, it is partial at most. | Cloudflare has dozens of places in partial outage or maintenance on any day; Azure's feed gives no impact, so a one-region "outage" read as major. |
| `official` | `rhealth` reads an rhealth.dev public status page (`/api/v1/public/status/<page>`): every part up is operational, some down partial, all down major, any other part status degraded. | zop.dev's own status page (`zop.dev/status`) reads this endpoint. |
| `official` | AWS feed dates carry zone names ("PDT"); Go parses an unknown zone name as UTC. | Incident start from the AWS feed can be off by the zone offset. Not fixed. |
| `http` | 2xx and 3xx are up; the expected text is searched in the first 256 KiB. | As specified. A redirect is followed only within the host; any other 3xx is the answer. |

## 3. Catalog decisions

| Service | Decision |
|---------|----------|
| one service per provider (2026-10-07) | `openai`, `anthropic`, `gemini-api` and `perplexity-api` are each the one service of their company. `chatgpt`, `claude`, `gemini` and `perplexity` are no longer services: each is a named alias (`also:`) of its provider, a slug and a name with its own `/is-<slug>-down` page that shows the provider's one status. `openai` and `chatgpt` read the same address, so it was one check done twice. |
| `anthropic`, `perplexity-api` | The `#component=` filter is gone: the one check reads the whole status page, for the API and the app. The page's own headline state is the status, so a problem with one component (claude.ai, say) shows as the provider's status, with the vendor's incident title. The monitor ID holds the URL, so the status-page history of both starts again from this change; the old rows stay in the database under the old monitor ID. |
| `anthropic` (2026-12-12) | `components: ["Claude API (api.anthropic.com)", "claude.ai"]`: the API and the app still both count; the page's other products no longer do (I20). |
| `gemini-api` | The API is `gemini-api` (alias `google-gemini`); `gemini`, which is what people type, is its named alias. The website check of `gemini.google.com` went with the app: a website that answers is not a status. |
| `gemini-api` | ~~No `official`.~~ Changed 2026-12-22: the official source is the **Gemini app's**, Google's Workspace dashboard read for product id `npdyhgECDJ6tB66MxXyo` (format `gworkspace`). Gemini API status is still HTML only (`aistudio.google.com/status`, fetched 2026-12-22). Every link to the page says "for the Gemini app, not the Gemini API" (`covers:`). The product list (`products.json`) names the id "Gemini"; its incidents on 2026-02-18, 2026-05-04, 2026-06-10 and 2026-09-11 are about gemini.google.com and the Gemini apps. |
| `notebooklm` (2026-12-22) | Same dashboard, product id `sqTm5ZmzCmb66kvyzcNS`, which Google lists as "Gemini Notebook". It is NotebookLM: its incidents (2026-05-19) say "NotebookLM customers are experiencing…". |
| `mistral` | ~~No `official`~~ (`status.mistral.ai` answered with a Cloudflare challenge on 2026-10-04). Retried 2026-12-22: `status.mistral.ai/api/v2/summary.json` answers JSON and parses as `statuspage`. Added. |
| `qwen` | **No `official`.** No machine-readable status found for Alibaba Cloud Model Studio. Not retried on 2026-12-22: no status host to try. |
| `openrouter` | **No `official`** (the placeholder's `api/v2/summary.json` returns 403 AccessDenied; no feed found). An `http` check on the website is kept as a note; it is never the status, which is our calls through its API. |
| `midjourney` | Retried 2026-12-22: `status.midjourney.com` is still hand-written HTML (`/feed` and `/api/v2/summary.json` answer 404). Moved to the voice, image and video category. **No `official`**: the status page is hand-written HTML. The only monitor is an `http` fetch of that page expecting the word "Midjourney", which shows the page is up, not that Midjourney is. It is a note on Midjourney's own page: Midjourney has no status and is shown as "coming soon" (2026-10-07). |
| `openai`, `anthropic`, `perplexity-api`, `midjourney` | No `http` check on the app itself: `chatgpt.com`, `claude.ai`, `www.perplexity.ai` and `www.midjourney.com` returned 403 to a non-browser client. |
| `openai` | Reads the whole OpenAI status page. The component names seen ("Chat Completions", "ChatGPT Work", ...) did not give one clean component per product. |
| `azure-openai` | Official feed is the global Azure status feed: it only carries broad Azure incidents, not Azure OpenAI ones specifically. Model IDs are deployment names and must match the operator's own deployments. |
| `bedrock` | Official feed is the us-east-1 Bedrock feed whatever `AWS_REGION` is. |
| `cohere` | Probed through the OpenAI-compatible endpoint (`/compatibility/v1`), which Cohere documents with streaming. |
| `huggingface` | `llm.openai` against `router.huggingface.co/v1` (documented OpenAI-compatible, chat only). |
| `replicate` | `official` + `http` only: no OpenAI-compatible endpoint. `replicatestatus.com` now redirects to Cloudflare's status site, where "Replicate" is a component. `REPLICATE_API_TOKEN` is unused. |
| `fal` | `official` + `http` only: queue API for media models, no chat endpoint. `FAL_KEY` is unused. |
| `cloudflare-ai-gateway` | `official` only. The compatible endpoint is `gateway.ai.cloudflare.com/v1/{account_id}/{gateway_id}/compat/chat/completions` with a `cf-aig-authorization` header; the schema has no key name or header style for it. |
| `vercel-ai-gateway` | Models carry no `provider:`; only OpenRouter feeds the "via" rows, as specified. |
| `groq`, `huggingface` | Llama models chosen over `gpt-oss` because they do not reason, so 5 tokens is enough for "OK". |
| `gemini-api`, OpenRouter | Flagship is `gemini-3.1-pro-preview`, a preview model, because it is the newest Pro model Google lists. |
| `langsmith` | US region page only (`gcp-us`). |
| all | `hide_comparisons` is false everywhere. No provider terms were read, so no restriction on publishing benchmarks was found **or ruled out**. |

## 4. Verified on 2026-10-04

"Fetched" means an unauthenticated request from this machine; "parsed live"
means the `official` prober read the real endpoint and returned a state.

### Status endpoints (28, all parsed live)

| Service | Format | URL | How |
|---------|--------|-----|-----|
| openai | incidentio | `status.openai.com/api/v2/summary.json` | fetched; ULID page id; no `incidents` key |
| anthropic | statuspage | `status.claude.com/api/v2/summary.json` | fetched; `status.anthropic.com` 301s here; components "Claude API (api.anthropic.com)" and "claude.ai" present, read as one page |
| azure-openai | rss | `azure.status.microsoft/en-us/status/feed/` | fetched; RSS, empty |
| bedrock | rss | `status.aws.amazon.com/rss/bedrock-us-east-1.rss` | fetched; RSS, empty |
| groq | incidentio | `groqstatus.com/api/v2/summary.json` | fetched |
| deepseek | rss | `status.deepseek.com/history.rss` | fetched; `api/v2/summary.json` is 404 |
| xai | rss | `status.x.ai/feed.xml` | fetched; the HTML page itself is 403 |
| cohere | incidentio | `status.cohere.com/api/v2/summary.json` | fetched |
| together | rss | `status.together.ai/feed.rss` | fetched; BetterStack |
| fireworks | incidentio | `status.fireworks.ai/api/v2/summary.json` | fetched |
| cerebras | statuspage | `status.cerebras.ai/api/v2/summary.json` | fetched |
| perplexity-api | incidentio | `status.perplexity.com/api/v2/summary.json` | fetched; component "API" present, read as one page |
| kimi | statuspage | `status.moonshot.cn/api/v2/summary.json` | fetched |
| vercel-ai-gateway | statuspage | `www.vercel-status.com/api/v2/summary.json` | fetched; component "AI Gateway" present |
| cloudflare-ai-gateway | statuspage | `www.cloudflarestatus.com/api/v2/summary.json` | fetched; component "AI Gateway" present |
| replicate | statuspage | same Cloudflare URL | fetched; component "Replicate" present |
| huggingface | rss | `status.huggingface.co/feed.rss` | fetched; BetterStack |
| fal | instatus | `status.fal.ai/summary.json` | fetched; `{"page":{"status":"UP"}}` |
| github-copilot | statuspage | `www.githubstatus.com/api/v2/summary.json` | fetched; component "Copilot" present |
| cursor | statuspage | `status.cursor.com/api/v2/summary.json` | fetched |
| windsurf | statuspage | `status.windsurf.com/api/v2/summary.json` | fetched; `status.codeium.com` 302s here |
| elevenlabs | incidentio | `status.elevenlabs.io/api/v2/summary.json` | fetched |
| runway | statuspage | `status.runwayml.com/api/v2/summary.json` | fetched |
| pinecone | statuspage | `status.pinecone.io/api/v2/summary.json` | fetched |
| langsmith | incidentio | `global.status.smith.langchain.com/gcp-us/api/v1/summary` | fetched; the `api/v2` copy there returns `status: null` |

### HTTP checks (14, all returned 200 through the prober)

openrouter.ai, huggingface.co, replicate.com, api.replicate.com, fal.ai,
gemini.google.com, github.com/features/copilot, cursor.com, windsurf.com
(redirects to devin.ai/desktop), status.midjourney.com, elevenlabs.io,
runway.com, www.pinecone.io, api.smith.langchain.com/ok.

### API base URLs (17: the endpoint exists and asks for a key)

`GET <base>/models` without a key: 401 for openai, anthropic, mistral, groq,
deepseek, xai, cohere (compatibility), together, fireworks, dashscope-intl,
moonshot.ai; 403 for gemini and cerebras; 200 (public list) for openrouter,
vercel ai-gateway and the Hugging Face router. Perplexity: `/models` 404,
`POST /chat/completions` 401.

### Model IDs (49 of 56)

| Where | IDs | Source |
|-------|-----|--------|
| OpenRouter (20) | every ID in `gateways.yaml` | present in `openrouter.ai/api/v1/models` |
| Vercel (2) | `openai/gpt-6-luna`, `anthropic/claude-opus-5.5` | present in `ai-gateway.vercel.sh/v1/models` |
| Hugging Face (2) | `meta-llama/Llama-3.1-8B-Instruct`, `meta-llama/Llama-3.3-70B-Instruct` | present in `router.huggingface.co/v1/models` |
| Anthropic (2) | `claude-haiku-4-5`, `claude-opus-5-5` | platform.claude.com models overview |
| OpenAI (2) | `gpt-6-luna`, `gpt-6-astra` | developers.openai.com models page, via page summary |
| Gemini (2) | `gemini-3.5-flash-lite`, `gemini-3.1-pro-preview` | ai.google.dev models page, via page summary |
| Groq (2) | `llama-3.1-8b-instant`, `llama-3.3-70b-versatile` | console.groq.com production models, via page summary |
| DeepSeek (2) | `deepseek-flash`, `deepseek-v4-pro` | api-docs.deepseek.com pricing, via page summary |
| xAI (2) | `grok-4.3`, `grok-4.7` | docs.x.ai models, via page summary |
| Cerebras (2) | `qwen-3.8-27b`, `gpt-oss-120b` | inference-docs.cerebras.ai, via page summary |
| Perplexity (2) | `sonar`, `sonar-pro` | docs.perplexity.ai, via page summary |
| Kimi (2) | `kimi-k2.6`, `kimi-k3` | both strings appear in platform.kimi.ai docs |
| Mistral (2) | `mistral-small-4-0-26-03`, `mistral-medium-3-5-26-04` | docs.mistral.ai models overview, via page summary |
| Cohere (1) | `command-a-plus-05-2026` | docs.cohere.com compatibility API example |
| Fireworks (2) | `…/glm-5p3-flash`, `…/kimi-k3` | appear in the Fireworks quickstart examples |
| Together (1) | `deepseek-ai/DeepSeek-V4-Pro-0813` | docs.together.ai serverless models, via page summary |
| Qwen (1) | `qwen3.8-max` | Alibaba Cloud OpenAI-compatibility page example |

"Via page summary" means the docs page was read through a summarising fetch,
not character by character. Treat those as one step short of verified.

## 5. Unverified

| Service | Field | Value used | Why unverified |
|---------|-------|------------|----------------|
| every LLM API | model answers `OK` within 5 tokens | all 56 inference rows | no API key; see risk 1 |
| azure-openai | model IDs | `gpt-6-luna`, `gpt-6-astra` | these are the operator's deployment names |
| azure-openai | base path | `<endpoint>/openai/v1` | Azure v1 API path from memory; not fetched |
| bedrock | cheap model | `amazon.nova-micro-v1:0` | from memory; may need an inference-profile ID (`us.amazon.nova-micro-v1:0`) |
| bedrock | flagship model | `anthropic.claude-opus-5-5` | Anthropic lists it as the ID for Bedrock's Messages-API endpoint; whether ConverseStream takes the same ID was not checked |
| bedrock | official page link | `health.aws.amazon.com/health/status` | from memory; not fetched |
| together | cheap model | `meta-llama/Llama-3.3-70B-Instruct-Turbo` | from memory; the docs summary did not name a non-experimental cheap model |
| cohere | cheap model | `command-r7b-12-2024` | the name is in OpenRouter's catalog; not confirmed on Cohere's compatibility endpoint |
| qwen | cheap model | `qwen-turbo` | mentioned on the docs page, not confirmed as current |
| qwen | base URL | `dashscope-intl.aliyuncs.com/compatible-mode/v1` | answers 401, but the docs now show a per-workspace URL (`{WorkspaceId}.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1`) |
| kimi | base URL | `api.moonshot.ai/v1` | answers 401; not read from the docs |
| kimi | official page | `status.moonshot.cn` | the page exists and parses, but it is the China-site status; `status.moonshot.ai` does not resolve |
| mistral, groq, together, xai, deepseek, fireworks, cerebras, perplexity-api | base URL path | as in `llm.yaml` | host answers 401 on `/models`; the exact path comes from memory except Fireworks, Cohere, Hugging Face and Vercel, which were read from docs |
| fireworks | tiers | `glm-5p3-flash` cheap, `kimi-k3` flagship | the IDs are in the docs; which is cheap and which is flagship is a guess |
| gemini-api | flagship | `gemini-3.1-pro-preview` | a preview model; may be withdrawn |
| openrouter, mistral, qwen, gemini-api, gemini, midjourney | `official` | none | no usable machine-readable page found (section 3) |
| incidentio (native) | open-incident fields | `current_worst_impact`, `created_at` | endpoint only seen with no incidents |
| all | `hide_comparisons` | `false` | provider terms were not read |

## 6. Counts

- Verified: 28 official monitors, 14 HTTP checks, 17 API base hosts, 49 of 56 model IDs = **108**.
- Unverified: **29** catalog facts (7 model IDs, 1 tier assignment, 11 base URL paths, 2 page links, 6 services with no official page, the incident.io native field names, and the terms question), plus one unmeasured behaviour that covers all 56 inference rows (risk 1).

## 7. Refusals about our account, not the provider's service

A reply that says "your key, your credit, your quota" says nothing about
whether the provider works. It is classed `auth_error` or `rate_limited`,
both of which are left out of every status and figure (`ErrClass.Ours`),
start no burst and, repeated, back the monitor off (see DECISIONS.md, Status
rules). Read on **2026-10-05**. The repository cites no vendor error
reference, and none was fetched for this table: every row that rests on a
vendor's wording is **unverified, classified conservatively**, which means
the class chosen is the one that cannot blame the provider.

| Reply | Class | Where | Basis |
|-------|-------|-------|-------|
| HTTP 401, 403 | `auth_error` | `probe.ClassifyStatus` | HTTP semantics. As before. |
| HTTP 402 Payment Required | `auth_error` (was `inconclusive` on a model call, `bad_response` on a liveness or http check) | `probe.ClassifyStatus`; stored rows through `probe.Reread` | **Seen live**: OpenRouter answered 402 to every model call of a key with no credit, 17,584 times in one day (2026-10-05), in 40 to 150 ms with no body stored. The status is verified; OpenRouter's documentation of it was not read. |
| HTTP 429 | `rate_limited` | `probe.ClassifyStatus` | HTTP semantics. As before. This covers Gemini `RESOURCE_EXHAUSTED` and OpenAI `insufficient_quota`, which both arrive as 429: a quota that is used up and a rate that is exceeded are the same class, and both are ours. Vendor wording unverified. |
| HTTP 403 with a billing or quota body | `auth_error` | `probe.ClassifyStatus` | By the status alone; the body is not read. |
| HTTP 400, 404, 422 on a model call whose body is an error about billing, credit, payment, the key or permission (`billing`, `credit`, `payment`, `insufficient_quota`, `invalid_api_key`, `api key`, `authentication_error`, `permission_error`, `permission_denied`, `unauthenticated`, or `"code": 401/402/403`) | `auth_error` (was `inconclusive`, which is also ours: only the name changes, and `/admin` now shows it as a key problem) | `kit.Account`, called by `kit.Infer` | Unverified, classified conservatively. The case in mind is Anthropic answering 400 `invalid_request_error` "Your credit balance is too low", and a `billing_error` type; both from memory. |
| The same body with a rate or quota word (`rate_limit`, `rate limit`, `resource_exhausted`, `too many requests`, `"code": 429`) | `rate_limited` | `kit.Account` | Unverified, classified conservatively. |
| A stream that opened with HTTP 200 and then carried an error frame of either kind above | `auth_error` or `rate_limited` (was `bad_response`, which **counted against the provider**) | `kit.Infer` | Unverified, classified conservatively. A gateway can only report an upstream refusal this way once the stream is open; OpenRouter's frame shape (`{"error":{"code":402,...}}`) is from memory. Only an error object is read (`"error":` or `"type":"error"`), never the text of a reply, and a reply that already contained `OK` still passes. |
| HTTP 400 on a liveness check whose body is an error about the key | `auth_error` (was `bad_response`) | `kit.Live` | Open risk 4: seen from xAI on 2026-10-04; the body wording is unverified. |
| Any other 4xx on a model call | `inconclusive`, as before | `kit.InferStatus` | Our request was refused (model ID, token limit): our catalog, not their outage. |
| An error that names the provider's own state (`overloaded_error`, a 5xx, a 529) | unchanged: `bad_response` or `server_error`, counted against the provider | | It is theirs. |
| Bedrock stream exceptions other than `throttlingException` (`validationException`, access or quota exceptions) | unchanged: `bad_response` | `exceptionClass` in `kinds/bedrock` | **Not changed.** An existing test fixes `validationException` as `bad_response`, and the exception names for access and quota in a ConverseStream are not verified. Initial-response refusals from Bedrock arrive as HTTP 403 and 429 and are covered above. |

## 8. Added on 2026-12-22

Each source below was fetched live on 2026-12-22 from the vendor's own status
host (no third-party tracker) and read through the `official` prober by
`TestLiveCatalogSources` (`OPENSI_LIVE_CATALOG=1`), which also checks that a
shared page has every component the catalog narrows it to. No new key, no
model call, no website check: each service has its official source only, read
at the usual official interval.

New categories: Coding tools (`coding`), Apps (`app`), Voice, image and video
(`media`), Agent and context tools (`agents`), Cloud and data (`infra`).
Existing services moved: GitHub Copilot, Cursor, Claude Code and Windsurf to
Coding tools; Midjourney, ElevenLabs and Runway to Voice, image and video;
Pinecone and LangSmith to Agent and context tools. Their slugs, sources and
monitor IDs are unchanged.

| Service | Category | Source (format) | Note |
|---------|----------|-----------------|------|
| Replit | coding | status.replit.com summary (statuspage) | |
| Bolt | coding | status.bolt.new summary (incidentio) | |
| Lovable | coding | status.lovable.dev summary (incidentio) | |
| v0 | coding | v0-status.com summary (incidentio) | Vercel's main page also has a "v0" component; v0's own page is used. |
| OpenAI Codex | coding | status.openai.com summary (incidentio), components "Codex on Web", "Codex API", "CLI", "VS Code extension", "Codex in ChatGPT Desktop" | A part of OpenAI's page, like Claude Code of Anthropic's. Sora has no component there and is not added. |
| Warp | coding | status.warp.dev summary (statuspage) | |
| Sourcegraph | coding | sourcegraphstatus.com summary (incidentio) | status.sourcegraph.com redirects there. |
| Amp | coding | ampcodestatus.com summary (incidentio) | |
| CodeRabbit | coding | status.coderabbit.ai/summary.json (instatus) | |
| Tabnine | coding | status.tabnine.com summary (statuspage) | |
| Mintlify | coding | status.mintlify.com summary (incidentio) | |
| NotebookLM | app | Google Workspace incidents.json (gworkspace) | See section 3. |
| Canva | app | www.canvastatus.com summary (statuspage) | |
| Notion | app | www.notion-status.com summary (incidentio) | status.notion.so redirects there. |
| Grammarly | app | status.grammarly.com summary (statuspage) | |
| Poe | app | status.poe.com summary (incidentio) | |
| Gamma | app | status.gamma.app/summary.json (instatus) | |
| Manus | app | status.manus.im summary (statuspage) | |
| Otter.ai | app | status.otter.ai summary (incidentio) | |
| Fireflies.ai | app | status.fireflies.ai/rss (rss) | |
| Writer | app | status.writer.com summary (statuspage) | |
| Jasper | app | status.jasper.ai/history.rss (rss) | |
| HeyGen | media | status.heygen.com summary (incidentio) | |
| Synthesia | media | status.synthesia.io summary (statuspage) | |
| Descript | media | status.descript.com summary (incidentio) | |
| VEED | media | status.veed.io summary (incidentio) | |
| Ideogram | media | status.ideogram.ai summary (statuspage) | |
| Stability AI | media | status.stability.ai summary (incidentio) | |
| Higgsfield | media | status.higgsfield.ai/index.json (betterstack) | |
| Luma AI | media | status.lumalabs.ai/index.json (betterstack) | |
| Deepgram | media | status.deepgram.com summary (statuspage) | |
| AssemblyAI | media | status.assemblyai.com summary (statuspage) | |
| Cartesia | media | status.cartesia.ai summary (incidentio) | |
| Qdrant | agents | status.qdrant.io/index.json (betterstack) | |
| Zilliz (Milvus) | agents | status.zilliz.com summary (statuspage) | |
| Chroma | agents | status.trychroma.com/summary.json (instatus) | |
| Jina AI | agents | status.jina.ai summary (statuspage) | |
| Exa | agents | status.exa.ai/summary.json (instatus) | |
| Tavily | agents | status.tavily.com summary (incidentio) | |
| Firecrawl | agents | status.firecrawl.dev/index.json (betterstack) | |
| Browserbase | agents | status.browserbase.com summary (incidentio) | |
| E2B | agents | status.e2b.dev summary (incidentio) | |
| Composio | agents | status.composio.dev/summary.json (instatus) | |
| Smithery | agents | status.smithery.ai/index.json (betterstack) | |
| Zapier | agents | status.zapier.com summary (incidentio) | |
| CrewAI | agents | status.crewai.com summary (incidentio) | |
| Letta | agents | status.letta.com/index.json (betterstack) | |
| Relevance AI | agents | status.relevanceai.com/index.json (betterstack) | |
| Vapi | agents | status.vapi.ai/index.json (betterstack) | |
| LiveKit | agents | status.livekit.io summary (statuspage) | |
| Retell AI | agents | status.retellai.com summary (statuspage) | |
| Langfuse | agents | status.langfuse.com summary (incidentio) | |
| Braintrust | agents | status.braintrust.dev summary (incidentio) | |
| Arize | agents | status.arize.com/history.rss (rss) | |
| Helicone | agents | status.helicone.ai/index.json (betterstack) | |
| Portkey | gateway | status.portkey.ai/feed.rss (rss) | |
| Baseten | inference | status.baseten.co summary (statuspage) | |
| Modal | inference | status.modal.com/index.json (betterstack) | |
| RunPod | inference | uptime.runpod.io/index.json (betterstack) | |
| Anyscale | inference | status.anyscale.com summary (statuspage) | |
| Supabase | infra | status.supabase.com summary (incidentio) | |
| Upstash | infra | status.upstash.com summary (statuspage) | Also serves Context7. |
| Neon | infra | neonstatus.com RSS (rss) | status.neon.tech redirects there. |
| ZopDev | infra | rhealth.dev/api/v1/public/status/zopdev (rhealth) | The endpoint zop.dev/status reads. |
| AWS | infra | health.aws.amazon.com/public/currentevents (awshealth) | fetched 2026-12-22; degraded: two disruptions, "Multiple services in Bahrain" and in UAE, open since March 2026. Bedrock keeps its own feed. |
| Microsoft Azure | infra | azure.status.microsoft/en-us/status/feed/ (rss, whole) | fetched 2026-12-22; operational, an empty feed. Azure OpenAI reads the same feed and names Microsoft Azure as its owner. The alias `azure` is now this service's slug. |
| Google Cloud | infra | status.cloud.google.com/incidents.json (gcloud) | fetched 2026-12-22; operational, no open incidents. |
| Cloudflare | infra | www.cloudflarestatus.com summary (statuspage, whole) | fetched 2026-12-22; degraded, "Minor Service Outage" headline with open incidents. The alias `cloudflare` moved here from Cloudflare AI Gateway. |
| GitHub | coding | www.githubstatus.com summary (statuspage, whole) | fetched 2026-12-22; operational. GitHub Copilot keeps its component. |
| DigitalOcean | infra | status.digitalocean.com summary (statuspage, whole) | fetched 2026-12-22; operational. |
| Netlify | infra | www.netlifystatus.com summary (statuspage, whole) | fetched 2026-12-22; operational. |

### Checked on 2026-12-22 and left out

| Service | Why |
|---------|-----|
| Character.AI, Suno, Freepik, Photoroom, Genspark, LMArena, Kling, CapCut, Weaviate, LlamaIndex, Cognition (Devin), Pydantic Logfire, Unstructured, Lambda | `status.<domain>` did not answer (the name did not resolve from here). No other official address was found; a vendor that has one can be added once it is read live. |
| QuillBot | `status.quillbot.com` redirects to a Google sign-in page. |
| Civitai | `status.civitai.com/api/status.json` is a format of its own; no prober reads it yet. |
| JetBrains AI, StackBlitz, n8n, Mem0, Dify | Status page is HTML with no feed or JSON. |
| Meta AI | `metastatus.com` is HTML only. |
| Microsoft Copilot | No public status page was found for the consumer app. |
| Google AI Studio | `aistudio.google.com/status` is HTML only; it remains an alias of `gemini-api`. |
| Sora | No Sora component on `status.openai.com`. |
| Weights & Biases | `status.wandb.com` redirects to CoreWeave's page, which covers another company's products. |
| Augment Code | `status.augmentcode.com` redirects to Harness's status page. |
| Voyage AI | Redirects to `voyageai-status.statuspage.io`, which this session's network did not allow; not checked. |
| Midjourney | Still HTML (section 3). |
| Adult companion apps | Not considered. |
| Heroku | A format of its own (`/api/v4/current-status`, green, yellow or red per system); not built this release. |
| Oracle Cloud | No JSON summary found at `ocistatus.oraclecloud.com`. |
| Fastly | The `www.fastlystatus.com` summary answered 403/404. |

## 9. Added on 2026-12-22: a second batch

96 services in `catalog/*_2.yaml`, each with its official status source only:
no key, no model call, no website check. All of them were read on 2026-12-23
through the site's own reader (`TestLiveCatalogSources`), and what it said was
compared with the vendor's public status page where that page opens to a
program. Three do not (Base44, Copy.ai, Glean), so those were not compared;
their sources state the page's state outright. The comparison was not complete:
a review found that Nomic and Akamai Cloud (Linode) did not match their pages,
and they were taken out.
A feed has no severity of its own: it is judged by the words of its newest
entry.

| Choice | Why |
|--------|-----|
| A service belongs when (A) it sells AI, or (B) AI products run on it. That assistants can connect to it is not a reason. | OpenSI Health watches AI services and what they run on, and assistants connect to most software. |
| Where a status host's `robots.txt` keeps crawlers out of `/api/`, the source is its feed at `/history.rss`. | The JSON summary is under `/api/` and the feed is not. A feed gives the state through its newest entry (section 2). |
| Base44, Copy.ai and Glean are read from their summary, though their `robots.txt` could not be read. | It answered 403 on 2026-12-23, which RFC 9309 counts as no rules. If it can be read later and closes `/api/`, their feeds answer at `/history.rss`. |
| The status pages of these services are not in the sitemap at first. `/llms.txt` lists them. | The rule of v0.1.12 (`internal/web/index_rules.go`): a new page waits until it holds an incident, a check of ours or a quoted source. |
| A model maker we do not call is under Inference platforms, not LLM APIs, and its row says "Model maker" (`label`). | An entry under LLM APIs is one we call: it needs a cheap and a flagship model. |

Voyage AI, left out in section 8, is in this batch, read from the feed of
`voyageai-status.statuspage.io`.

### Choices made in review

| Choice | Why |
|--------|-----|
| A source that is a whole platform, with many products or places, is marked `whole: true`: for example Crusoe, Nebius, Temporal and Fly.io. | One page covers many products and places. An incident in one of them is not all of the platform being down. |
| Picsart is `picsart-api`, "Picsart API", and does not answer to names of the app. | Its status page covers the API and Enterprise, not the app. |
| Mem says it covers the API only. | That is what its page lists. |
| Workato says it covers the Americas data center only. | `status.workato.com` calls itself "Workato Americas". |
| Lambda's entry is called Lambda Cloud. | It is the name of the product the page covers. |
| `kafka`, `elasticsearch`, `pip`, `particle`, `reflection`, `fly`, `pipecat`, `pipecat-cloud`, `deepeval` and `typesafe` are not aliases. | Each is the name of a piece of software or an everyday word, not of the service watched. Daily's page lists no Pipecat Cloud. |
| The finder leaves everything on the `finder/results` branch, the ready services too (`data/finder/found.yaml`), and opens no pull request. | A person adds a service, after comparing its reading with its public page. |
| The finder leaves to a person: a title with only part of the name, a platform's page in a format without `whole` (the `whole` column of `data/finder/names.csv` marks platforms outside infra), a feed that does not read like a status feed, and a name known only from OpenRouter's list. A name in `data/finder/declined.csv` is not looked up. | Each of these would be a guess, or has been decided already. |

### In the batch, then left out

| Service | Why |
|---------|-----|
| Docker | Its page counts an incident of its Sandboxes product that names no component, so narrowing to Docker Hub does not keep it out. |
| PyPI | `status.python.org` covers all Python infrastructure, and a feed cannot be narrowed. |
| Slack | Its feed read degraded from a notice while its page said "up and running". |
| Elastic Cloud | Its feed's newest entry read as closed while the page listed two open incidents. |
| MongoDB Atlas | Its feed read operational while the page still listed an open incident marked major. |
| Nomic | Its page showed an incident open since 4 December and its summary read operational. |
| Akamai Cloud (Linode) | Its page held a block storage incident open since 28 October that its feed no longer lists. |
| Bland AI | Its page had an incident open since 14 December; a feed entry stops counting after 7 days without an update, so it would have read operational too early. |
| Motion, Chutes, Respan | The parts to rely on are marked `not_monitored` on their Better Stack pages, so the page says nothing about them. |
| npm, InfluxDB Cloud | Not close enough to AI. |
| Kilo Code | Its feed read operational while the page said maintenance. |
| Dodo Payments, Vultr | Their feeds carry nothing that says an incident is over. |
| Paperspace, Confluent, NVIDIA NGC | Their feeds gave another severity than their pages: degraded and partial where the page said major, partial where it said minor. |
| Sentry, Apollo.io, Mixpanel, New Relic, Linear, Jira, Confluence, Asana, monday.com, HubSpot, Box, Dropbox, Webflow, Postman, Buildkite, Cloudinary, Pulumi, Contentful, Sanity, Plaid | Assistants connect to them; that is not a reason to list a service. |
| Figma, Lightning AI, SambaNova | A feed has no severity, and the words of theirs read too high. Replaying the first post of each incident listed on 2026-12-24, those read as a major outage that the page itself marks minor or none: 10 of 24, 5 of 25 and 2 of 14. The other feeds not marked `whole` had at most 2, and at most 1 where they list fewer than 24. Replayed on 2026-12-25 with the words of v0.1.29: 10 of 24, 6 of 25 and 2 of 14, so they stay out. |
| Firebase | Its page sends incidents of Firestore, Authentication, Functions and Storage to the Google Cloud page, so it would have read operational during them. |
| Koyeb | Its page lists each region, and an outage of one would have read as all of it. The Instatus format has no `whole`. |
| Calendly | Its feed has moved to `calendlystatus.com`, which was not read. |

Lambda, left out in section 8, is in this batch: `status.lambda.com` now
answers.

Labelbox, left out here at first (2 of 14), was added on 2026-12-25: with the
words of v0.1.29 one of its 14 first posts reads major where its page marks none,
within the limit of 1. It is read from its feed, beside SuperAnnotate. Its page
marks are those read earlier that day.
