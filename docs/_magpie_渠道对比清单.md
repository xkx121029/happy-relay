# magpie 可接入渠道对比清单

> 数据源：`E:/magpie/internal//catalog//bundled//api.json.gz`（326 个上游）+ `E:/magpie/internal//provider//presets.go`（71 个预设，已与项目同步）。
> 项目侧：`internal/store/presets_magpie.go` 71 条 + `presets.go` 账号渠道 12 条 + `presets_subs.go` 订阅预设 13 条。

## 汇总

| 分类 | 数量 | 说明 |
|---|---:|---|
| 已覆盖 | 32 | magpie 目录中已有对应预设（含 minimax/commandcode 别名） |
| 可直接接入 | 275 | 有明确 OpenAI 兼容 `api` 端点，填 Key 即可建渠道 |
| 需补默认端点 | 9 | 官方 SDK 型，magpie 未写 `api`，需补默认端点后再接入 |
| 账号授权类 | 4 | 订阅/账号令牌，需走 OAuth 或设备码登录流程 |
| 需适配 | 6 | Azure/Vertex/Bedrock/Watsonx/SAP/GitLab 等签名或网关协议 |
| **合计** | **326** | |

## 一、已覆盖（magpie 有、项目也能接）

| ID | 名称 | 状态 | 端点 | 鉴权环境变量 | 模型数 | 协议(npm) |
|---|---|---|---|---|---:|---|
| 302ai | 302.AI | 已覆盖 | https://api.302.ai/v1 | 302AI_API_KEY | 127 | @ai-sdk/openai-compatible |
| aihubmix | AIHubMix | 已覆盖 |  | AIHUBMIX_API_KEY | 147 | @aihubmix/ai-sdk-provider |
| alibaba-token-plan | Alibaba Token Plan | 已覆盖 | https://token-plan.maas.qwencloudapi.com/compatible-mode/v1 | ALIBABA_TOKEN_PLAN_API_KEY | 27 | @ai-sdk/openai-compatible |
| anthropic | Anthropic | 已覆盖 |  | ANTHROPIC_API_KEY | 16 | @ai-sdk/anthropic |
| azure | Azure | 已覆盖 |  | AZURE_RESOURCE_NAME, AZURE_API_KEY | 101 | @ai-sdk/azure |
| commandcode | CommandCode | 已覆盖 | https://api.commandcode.ai/provider/v1 | CMD_API_KEY | 90 | @ai-sdk/openai-compatible |
| deepseek | DeepSeek | 已覆盖 | https://api.deepseek.com | DEEPSEEK_API_KEY | 4 | @ai-sdk/openai-compatible |
| gmicloud | GMI Cloud | 已覆盖 | https://api.gmi-serving.com/v1 | GMICLOUD_API_KEY | 17 | @ai-sdk/openai-compatible |
| google | Google | 已覆盖 |  | GOOGLE_API_KEY, GOOGLE_GENERATIVE_AI_API_KEY, GEMINI_API_KEY | 36 | @ai-sdk/google |
| google-vertex | Vertex | 已覆盖 |  | GOOGLE_VERTEX_PROJECT, GOOGLE_VERTEX_LOCATION, GOOGLE_APPLICATION_CREDENTIALS | 52 | @ai-sdk/google-vertex |
| groq | Groq | 已覆盖 |  | GROQ_API_KEY | 13 | @ai-sdk/groq |
| kilo | Kilo Gateway | 已覆盖 | https://api.kilo.ai/api/gateway | KILO_API_KEY | 456 | @ai-sdk/openai-compatible |
| lmstudio | LMStudio | 已覆盖 | http://127.0.0.1:1234/v1 | LMSTUDIO_API_KEY | 3 | @ai-sdk/openai-compatible |
| longcat | LongCat | 已覆盖 | https://api.longcat.chat/openai | LONGCAT_API_KEY | 2 | @ai-sdk/openai-compatible |
| minimax | MiniMax (minimax.io) | 已覆盖 | https://api.minimax.io/anthropic/v1 | MINIMAX_API_KEY | 8 | @ai-sdk/anthropic |
| minimax-cn | MiniMax (minimax.cn) | 已覆盖 | https://api.minimax.cn/anthropic/v1 | MINIMAX_API_KEY | 8 | @ai-sdk/anthropic |
| mistral | Mistral | 已覆盖 |  | MISTRAL_API_KEY | 24 | @ai-sdk/mistral |
| modelscope | ModelScope | 已覆盖 | https://api-inference.modelscope.cn/v1 | MODELSCOPE_API_KEY | 7 | @ai-sdk/openai-compatible |
| nebius | Nebius Token Factory | 已覆盖 | https://api.tokenfactory.nebius.com/v1 | NEBIUS_API_KEY | 24 | @ai-sdk/openai-compatible |
| nvidia | Nvidia | 已覆盖 | https://integrate.api.nvidia.com/v1 | NVIDIA_API_KEY | 30 | @ai-sdk/openai-compatible |
| ollama-cloud | Ollama Cloud | 已覆盖 | https://ollama.com/v1 | OLLAMA_API_KEY | 28 | @ai-sdk/openai-compatible |
| openai | OpenAI | 已覆盖 |  | OPENAI_API_KEY | 46 | @ai-sdk/openai |
| opencode-go | OpenCode Go | 已覆盖 | https://opencode.ai/inference/go/openai/v1 | OPENCODE_API_KEY | 45 | @ai-sdk/openai-compatible |
| openrouter | OpenRouter | 已覆盖 | https://openrouter.ai/api/v1 | OPENROUTER_API_KEY | 368 | @openrouter/ai-sdk-provider |
| siliconflow | SiliconFlow | 已覆盖 | https://api.siliconflow.com/v1 | SILICONFLOW_API_KEY | 57 | @ai-sdk/openai-compatible |
| stepfun | StepFun (China) | 已覆盖 | https://api.stepfun.com/v1 | STEPFUN_API_KEY | 10 | @ai-sdk/openai-compatible |
| synthetic | Synthetic | 已覆盖 | https://api.synthetic.new/openai/v1 | SYNTHETIC_API_KEY | 7 | @ai-sdk/openai-compatible |
| vercel | Vercel AI Gateway | 已覆盖 |  | AI_GATEWAY_API_KEY | 420 | @ai-sdk/gateway |
| volcengine | Volcengine Ark | 已覆盖 | https://ark.cn-beijing.volces.com/api/v3 | ARK_API_KEY | 18 | @ai-sdk/openai-compatible |
| xai | xAI | 已覆盖 |  | XAI_API_KEY | 11 | @ai-sdk/xai |
| xiaomi | Xiaomi | 已覆盖 | https://api.xiaomimimo.com/v1 | XIAOMI_API_KEY | 3 | @ai-sdk/openai-compatible |
| zai | Z.AI | 已覆盖 | https://api.z.ai/api/paas/v4 | ZHIPU_API_KEY | 21 | @ai-sdk/openai-compatible |

## 二、可直接接入（优先补充，填 Key 即用）

| ID | 名称 | 状态 | 端点 | 鉴权环境变量 | 模型数 | 协议(npm) |
|---|---|---|---|---|---:|---|
| abacus | Abacus | 可直接接入（OpenAI 兼容 API） | https://routellm.abacus.ai/v1 | ABACUS_API_KEY | 50 | @ai-sdk/openai-compatible |
| abliteratedllm | AbliteratedLLM | 可直接接入（OpenAI 兼容 API） | https://api.abliteratedllm.dev/v1 | ABLITERATEDLLM_API_KEY | 16 | @ai-sdk/openai-compatible |
| abliteration-ai | abliteration.ai | 可直接接入（OpenAI 兼容 API） | https://api.abliteration.ai/v1 | ABLIT_KEY | 4 | @ai-sdk/openai-compatible |
| above | above.dev | 可直接接入（OpenAI 兼容 API） | https://api.above.dev/v1 | ABOVE_API_KEY | 10 | @ai-sdk/openai-compatible |
| adaption | Adaption | 可直接接入（OpenAI 兼容 API） | https://api.prod.adaptionlabs.ai/api/v1 | ADAPTION_API_KEY | 7 | @ai-sdk/openai-compatible |
| adzuki | Adzuki AI | 可直接接入（OpenAI 兼容 API） | https://adzukiai.com/v1 | ADZUKI_API_KEY | 12 | @ai-sdk/openai-compatible |
| agentrouter | AgentRouter | 可直接接入（OpenAI 兼容 API） | https://agentrouter.org/v1 | AGENTROUTER_API_KEY | 5 | @ai-sdk/openai-compatible |
| agnes | Agnes AI | 可直接接入（OpenAI 兼容 API） | https://apihub.agnes-ai.com/v1 | AGNES_API_KEY | 4 | @ai-sdk/openai-compatible |
| ai-router | AI-ROUTER | 可直接接入（OpenAI 兼容 API） | https://api.ai-router.dev/v1 | AI_ROUTER_API_KEY | 5 | @ai-sdk/openai-compatible |
| aiand | ai& | 可直接接入（OpenAI 兼容 API） | https://api.aiand.com/v1 | AIAND_API_KEY | 11 | @ai-sdk/openai-compatible |
| aigrow | AIGROW | 可直接接入（OpenAI 兼容 API） | https://aigrow.gg/v1 | AIGROW_API_KEY | 9 | @ai-sdk/openai-compatible |
| aimlapi | AI/ML API | 可直接接入（OpenAI 兼容 API） | https://api.aimlapi.com/v1 | AIMLAPI_API_KEY | 155 | @ai-sdk/openai-compatible |
| ainetcafe | ainetcafe | 可直接接入（OpenAI 兼容 API） | https://microquickjs.com/v1 | AINETCAFE_API_KEY | 1 | @ai-sdk/openai-compatible |
| aipg | AI Power Grid | 可直接接入（OpenAI 兼容 API） | https://api.aipowergrid.io/v1 | AIPG_API_KEY | 2 | @ai-sdk/openai-compatible |
| aistupidlevel | AI Stupid Level | 可直接接入（OpenAI 兼容 API） | https://aistupidlevel.info/v1 | AISTUPIDLEVEL_API_KEY | 10 | @ai-sdk/openai-compatible |
| aixy | Aixy | 可直接接入（OpenAI 兼容 API） | https://api.aixy-gateway.com/v1 | AIXY_API_KEY | 13 | @ai-sdk/openai-compatible |
| aki-io | AKI.IO | 可直接接入（OpenAI 兼容 API） | https://aki.io/openai/v1 | AKI_IO_API_KEY | 8 | @ai-sdk/openai-compatible |
| alibaba | Alibaba | 可直接接入（OpenAI 兼容 API） | https://dashscope-intl.aliyuncs.com/compatible-mode/v1 | DASHSCOPE_API_KEY | 47 | @ai-sdk/openai-compatible |
| alibaba-cn | Alibaba (China) | 可直接接入（OpenAI 兼容 API） | https://dashscope.aliyuncs.com/compatible-mode/v1 | DASHSCOPE_API_KEY | 58 | @ai-sdk/openai-compatible |
| alibaba-coding-plan | Alibaba Coding Plan | 可直接接入（OpenAI 兼容 API） | https://coding-intl.dashscope.aliyuncs.com/v1 | ALIBABA_CODING_PLAN_API_KEY | 6 | @ai-sdk/openai-compatible |
| alibaba-coding-plan-cn | Alibaba Coding Plan (China) | 可直接接入（OpenAI 兼容 API） | https://coding.dashscope.aliyuncs.com/v1 | ALIBABA_CODING_PLAN_API_KEY | 6 | @ai-sdk/openai-compatible |
| alibaba-token-plan-cn | Alibaba Token Plan (China) | 可直接接入（OpenAI 兼容 API） | https://token-plan.maas.qianwenaiapi.com/compatible-mode/v1 | ALIBABA_TOKEN_PLAN_API_KEY | 27 | @ai-sdk/openai-compatible |
| ambient | Ambient | 可直接接入（OpenAI 兼容 API） | https://api.ambient.xyz/v1 | AMBIENT_API_KEY | 8 | @ai-sdk/openai-compatible |
| amd | AMD | 可直接接入（OpenAI 兼容 API） | https://developer.amd.com.cn/radeon/api/v1 | AMD_API_KEY | 11 | @ai-sdk/openai-compatible |
| amd-tokenlab | AMD Token Lab | 可直接接入（OpenAI 兼容 API） | https://api.tokenlab.amd.com/v1 | AMD_TOKENLAB_API_KEY | 7 | @ai-sdk/openai-compatible |
| anonrouter | AnonRouter | 可直接接入（OpenAI 兼容 API） | https://api.anonrouter.ai/v1 | ANONROUTER_API_KEY | 3 | @ai-sdk/openai-compatible |
| anyapi | AnyAPI | 可直接接入（OpenAI 兼容 API） | https://api.anyapi.ai/v1 | ANYAPI_API_KEY | 30 | @ai-sdk/openai-compatible |
| apiko | APIKO | 可直接接入（OpenAI 兼容 API） | https://api.apiko.app/v1 | APIKO_API_KEY | 3 | @ai-sdk/openai-compatible |
| arcee | Arcee | 可直接接入（OpenAI 兼容 API） | https://api.arcee.ai/api/v1 | ARCEE_API_KEY | 11 | @ai-sdk/openai-compatible |
| atomic-chat | Atomic Chat | 可直接接入（OpenAI 兼容 API） | http://127.0.0.1:1337/v1 | ATOMIC_CHAT_API_KEY | 5 | @ai-sdk/openai-compatible |
| augure | Augure | 可直接接入（OpenAI 兼容 API） | https://api.augureai.ca/v1 | AUGURE_API_KEY | 6 | @ai-sdk/openai-compatible |
| auriko | Auriko | 可直接接入（OpenAI 兼容 API） | https://api.auriko.ai/v1 | AURIKO_API_KEY | 15 | @ai-sdk/openai-compatible |
| autarcho | Autarcho | 可直接接入（OpenAI 兼容 API） | https://api.autarcho.com/v1 | AUTARCHO_API_KEY | 1 | @ai-sdk/openai-compatible |
| bailing | Bailing | 可直接接入（OpenAI 兼容 API） | https://api.ant-ling.com/v1 | BAILING_API_TOKEN | 5 | @ai-sdk/openai-compatible |
| baseten | Baseten | 可直接接入（OpenAI 兼容 API） | https://inference.baseten.co/v1 | BASETEN_API_KEY | 18 | @ai-sdk/openai-compatible |
| bee | Bee by HEOSSI | 可直接接入（OpenAI 兼容 API） | https://api.bee.heossi.com/bee | BEE_API_KEY | 6 | @ai-sdk/openai-compatible |
| berget | Berget.AI | 可直接接入（OpenAI 兼容 API） | https://api.berget.ai/v1 | BERGET_API_KEY | 4 | @ai-sdk/openai-compatible |
| blueclaw | Blue Claw | 可直接接入（OpenAI 兼容 API） | https://openai.blueclaw.network/v1 | BLUECLAW_API_KEY | 1 | @ai-sdk/openai-compatible |
| bothub | Bothub | 可直接接入（OpenAI 兼容 API） | https://openai.bothub.ru/v1 | BOTHUB_API_KEY | 8 | @ai-sdk/openai-compatible |
| boundless | Boundless | 可直接接入（OpenAI 兼容 API） | https://api.inference.boundless.network/v1 | BOUNDLESS_API_KEY | 20 | @ai-sdk/openai-compatible |
| bumo | Bumo Router | 可直接接入（OpenAI 兼容 API） | https://router.bumo.ai/v1 | BUMO_API_KEY | 20 | @ai-sdk/openai-compatible |
| byteplus | BytePlus ModelArk | 可直接接入（OpenAI 兼容 API） | https://ark.ap-southeast.bytepluses.com/api/v3 | BYTEPLUS_API_KEY | 14 | @ai-sdk/openai-compatible |
| cedarllm | CedarLLM | 可直接接入（OpenAI 兼容 API） | https://api.cedarllm.com/v1 | CEDARLLM_API_KEY | 1 | @ai-sdk/openai-compatible |
| cheapaimodel | cheapaimodel | 可直接接入（OpenAI 兼容 API） | https://api.cheapaimodel.ai/v1 | CHEAPAIMODEL_API_KEY | 5 | @ai-sdk/openai-compatible |
| cheapest-token | CheapestToken | 可直接接入（OpenAI 兼容 API） | https://api.cheapest-token.com/v1 | CHEAPEST_TOKEN_API_KEY | 19 | @ai-sdk/openai-compatible |
| cheapllm | cheapllm.shop | 可直接接入（OpenAI 兼容 API） | https://cheapllm.shop/v1 | CHEAPLLM_API_KEY | 1 | @ai-sdk/openai-compatible |
| chutes | Chutes | 可直接接入（OpenAI 兼容 API） | https://llm.chutes.ai/v1 | CHUTES_API_KEY | 25 | @ai-sdk/openai-compatible |
| claudinio | Claudinio | 可直接接入（OpenAI 兼容 API） | https://api.claudin.io/v1 | CLAUDINIO_API_KEY | 3 | @ai-sdk/openai-compatible |
| cline-pass | ClinePass | 可直接接入（OpenAI 兼容 API） | https://api.cline.bot/api/v1 | CLINE_API_KEY | 19 | @ai-sdk/openai-compatible |
| cloudferro-sherlock | CloudFerro Sherlock | 可直接接入（OpenAI 兼容 API） | https://api-sherlock.cloudferro.com/openai/v1/ | CLOUDFERRO_SHERLOCK_API_KEY | 5 | @ai-sdk/openai-compatible |
| cloudflare-workers-ai | Cloudflare Workers AI | 可直接接入（OpenAI 兼容 API） | https://api.cloudflare.com/client/v4/accounts/${CLOUDFLARE_ACCOUNT_ID}/ai/v1 | CLOUDFLARE_ACCOUNT_ID, CLOUDFLARE_API_KEY | 18 | @ai-sdk/openai-compatible |
| concentrate | Concentrate | 可直接接入（OpenAI 兼容 API） | https://api.concentrate.ai/v1 | CONCENTRATE_API_KEY | 158 | @ai-sdk/openai |
| confidential-ai | Confidential AI | 可直接接入（OpenAI 兼容 API） | https://api.confidential.ai/v1 | CONFIDENTIAL_API_KEY | 1 | @ai-sdk/openai-compatible |
| coralbricks | CoralBricks | 可直接接入（OpenAI 兼容 API） | https://inference.coralbricks.ai/v1 | CORAL_API_KEY | 1 | @ai-sdk/openai-compatible |
| cortecs | Cortecs | 可直接接入（OpenAI 兼容 API） | https://api.cortecs.ai/v1 | CORTECS_API_KEY | 110 | @ai-sdk/openai-compatible |
| crossmodel | CrossModel | 可直接接入（OpenAI 兼容 API） | https://api.crossmodel.ai/v1 | CROSSMODEL_API_KEY | 76 | @ai-sdk/openai-compatible |
| crusoe | Crusoe | 可直接接入（OpenAI 兼容 API） | https://api.inference.crusoecloud.com/v1 | CRUSOE_API_KEY | 14 | @ai-sdk/openai-compatible |
| daoxe | DaoXE | 可直接接入（OpenAI 兼容 API） | https://daoxe.com/v1 | DAOXE_API_KEY | 9 | @ai-sdk/openai-compatible |
| databricks | Databricks | 可直接接入（OpenAI 兼容 API） | https://${DATABRICKS_HOST}/ai-gateway/mlflow/v1 | DATABRICKS_HOST, DATABRICKS_TOKEN | 61 | @ai-sdk/openai-compatible |
| digitalocean | DigitalOcean | 可直接接入（OpenAI 兼容 API） | https://inference.do-ai.run/v1 | DIGITALOCEAN_ACCESS_TOKEN | 88 | @ai-sdk/openai-compatible |
| dinference | DInference | 可直接接入（OpenAI 兼容 API） | https://api.dinference.com/v1 | DINFERENCE_API_KEY | 3 | @ai-sdk/openai-compatible |
| dothoosh | DotHoosh | 可直接接入（OpenAI 兼容 API） | https://gateway.dothoosh.com/v1 | DOTHOOSH_API_KEY | 16 | @ai-sdk/openai-compatible |
| doubleword | Doubleword | 可直接接入（OpenAI 兼容 API） | https://api.doubleword.ai/v1 | DOUBLEWORD_API_KEY | 18 | @ai-sdk/openai-compatible |
| drun | D.Run (China) | 可直接接入（OpenAI 兼容 API） | https://chat.d.run/v1 | DRUN_API_KEY | 3 | @ai-sdk/openai-compatible |
| ebcloud | EBCloud | 可直接接入（OpenAI 兼容 API） | https://maas-api.ebcloud.com/v1 | EBCLOUD_API_KEY | 4 | @ai-sdk/openai-compatible |
| echo | Echo | 可直接接入（OpenAI 兼容 API） | https://echo.tracerml.ai/v1 | ECHO_API_KEY | 1 | @ai-sdk/openai-compatible |
| edenai | Eden AI | 可直接接入（OpenAI 兼容 API） | https://api.edenai.run/v3 | EDENAI_API_KEY | 259 | @ai-sdk/openai-compatible |
| empiriolabs | EmpirioLabs AI | 可直接接入（OpenAI 兼容 API） | https://api.empiriolabs.ai/v1 | EMPIRIOLABS_API_KEY | 65 | @ai-sdk/openai-compatible |
| engy | engy | 可直接接入（OpenAI 兼容 API） | https://api.engy.ai/v1 | ENGY_API_KEY | 10 | @ai-sdk/openai-compatible |
| entrim | Entrim | 可直接接入（OpenAI 兼容 API） | https://api.entrim.ai/v1 | ENTRIM_API_KEY | 4 | @ai-sdk/openai-compatible |
| evroc | evroc | 可直接接入（OpenAI 兼容 API） | https://models.think.evroc.com/v1 | EVROC_API_KEY | 16 | @ai-sdk/openai-compatible |
| ezkielyna | Ezkielyna | 可直接接入（OpenAI 兼容 API） | https://api.ezkielyna.store/v1 | EZKIELYNA_API_KEY | 5 | @ai-sdk/openai-compatible |
| fastrouter | FastRouter | 可直接接入（OpenAI 兼容 API） | https://go.fastrouter.ai/api/v1 | FASTROUTER_API_KEY | 51 | @ai-sdk/openai-compatible |
| fiftyx | 50X | 可直接接入（OpenAI 兼容 API） | https://api.ai.50x.energy/v1 | FIFTYX_API_KEY | 1 | @ai-sdk/openai-compatible |
| fireworks-ai | Fireworks AI | 可直接接入（OpenAI 兼容 API） | https://api.fireworks.ai/inference/v1/ | FIREWORKS_API_KEY | 42 | @ai-sdk/openai-compatible |
| fortytwo | Fortytwo | 可直接接入（OpenAI 兼容 API） | https://api.fortytwo.network/v1 | FORTYTWO_API_KEY | 2 | @ai-sdk/openai-compatible |
| freemodel | FreeModel | 可直接接入（OpenAI 兼容 API） | https://cc.freemodel.dev/v1 | FREEMODEL_API_KEY | 5 | @ai-sdk/anthropic |
| frequency | Frequency | 可直接接入（OpenAI 兼容 API） | https://llm.scalefrequency.com/v2 | FREQUENCY_API_KEY | 1 | @ai-sdk/openai-compatible |
| friendli | Friendli | 可直接接入（OpenAI 兼容 API） | https://api.friendli.ai/serverless/v1 | FRIENDLI_TOKEN | 4 | @ai-sdk/openai-compatible |
| frogbot | FrogBot | 可直接接入（OpenAI 兼容 API） | https://app.frogbot.ai/api/v1 | FROGBOT_API_KEY | 46 | @ai-sdk/openai-compatible |
| gisoo | Gisoo | 可直接接入（OpenAI 兼容 API） | https://gisoo.pro/api/v1 | GISOO_API_KEY | 16 | @ai-sdk/openai-compatible |
| graphn | GraphN | 可直接接入（OpenAI 兼容 API） | https://model.graphn.ai/v1 | GRAPHN_API_KEY | 7 | @ai-sdk/openai-compatible |
| greenpt | GreenPT | 可直接接入（OpenAI 兼容 API） | https://api.greenpt.ai/v1 | GREENPT_API_KEY | 41 | @ai-sdk/openai-compatible |
| helicone | Helicone | 可直接接入（OpenAI 兼容 API） | https://ai-gateway.helicone.ai/v1 | HELICONE_API_KEY | 89 | @ai-sdk/openai-compatible |
| hetzner | Hetzner | 可直接接入（OpenAI 兼容 API） | https://inference.hetzner.com/v1 | HETZNER_API_KEY | 5 | @ai-sdk/openai-compatible |
| hopper | Hopper | 可直接接入（OpenAI 兼容 API） | https://api.withhopper.com/v1 | HOPPER_API_KEY | 2 | @ai-sdk/openai-compatible |
| hostinger-router | Hostinger Router | 可直接接入（OpenAI 兼容 API） | https://router.hostinger.com/v1 | HOSTINGER_ROUTER_API_KEY | 7 | @ai-sdk/openai-compatible |
| hpc-ai | HPC-AI | 可直接接入（OpenAI 兼容 API） | https://api.hpc-ai.com/inference/v1 | HPC_AI_API_KEY | 6 | @ai-sdk/openai-compatible |
| huawei-maas | Huawei Cloud MAAS | 可直接接入（OpenAI 兼容 API） | https://api.modelarts-maas.com/openai/v1 | MAAS_API_KEY | 8 | @ai-sdk/openai-compatible |
| hubris | Hubris | 可直接接入（OpenAI 兼容 API） | https://api.hubris.pw/v1 | HUBRIS_API_KEY | 16 | @ai-sdk/openai-compatible |
| huggingface | Hugging Face | 可直接接入（OpenAI 兼容 API） | https://router.huggingface.co/v1 | HF_TOKEN | 105 | @ai-sdk/openai-compatible |
| humain | HUMAIN | 可直接接入（OpenAI 兼容 API） | https://api.node.humainaic.com/v1 | HUMAIN_API_KEY | 2 | @ai-sdk/openai-compatible |
| hyper | Charm Hyper | 可直接接入（OpenAI 兼容 API） | https://hyper.charm.land/v1 | HYPER_API_KEY | 19 | @ai-sdk/openai-compatible |
| impossibl | Impossibl | 可直接接入（OpenAI 兼容 API） | https://api.impossibl.com/v1 | IMPOSSIBL_API_KEY | 67 | @ai-sdk/openai-compatible |
| inception | Inception | 可直接接入（OpenAI 兼容 API） | https://api.inceptionlabs.ai/v1/ | INCEPTION_API_KEY | 4 | @ai-sdk/openai-compatible |
| inceptron | Inceptron | 可直接接入（OpenAI 兼容 API） | https://api.inceptron.io/v1 | INCEPTRON_API_KEY | 6 | @ai-sdk/openai-compatible |
| inco | Inco | 可直接接入（OpenAI 兼容 API） | https://api.inco.ai/v1 | INCO_API_KEY | 3 | @ai-sdk/openai-compatible |
| infer | Infer by Flow7 | 可直接接入（OpenAI 兼容 API） | https://infer.flow7.org/v1 | INFER_API_KEY | 10 | @ai-sdk/openai |
| inferall | InferAll | 可直接接入（OpenAI 兼容 API） | https://api.inferall.ai/v1 | INFERALL_API_KEY | 4 | @ai-sdk/openai-compatible |
| inference | Inference | 可直接接入（OpenAI 兼容 API） | https://api.inference.net/v1 | INFERENCE_API_KEY | 3 | @ai-sdk/openai-compatible |
| inference-coop | Inference Cooperative | 可直接接入（OpenAI 兼容 API） | https://gateway.inference.coop/v1 | INFERENCE_COOP_API_KEY | 8 | @ai-sdk/openai-compatible |
| inferenceapis | Inference APIs | 可直接接入（OpenAI 兼容 API） | https://api.inferenceapis.com/v1 | INFERENCEAPIS_API_KEY | 11 | @ai-sdk/openai-compatible |
| inferris | Inferris | 可直接接入（OpenAI 兼容 API） | https://api.inferris.ai/v1 | INFERRIS_API_KEY | 4 | @ai-sdk/openai-compatible |
| infersia | Infersia | 可直接接入（OpenAI 兼容 API） | https://api.infersia.com/v1 | INFERSIA_API_KEY | 6 | @ai-sdk/openai-compatible |
| inferx | InferX | 可直接接入（OpenAI 兼容 API） | https://model.inferx.net/endpoints/v1 | INFERX_API_KEY | 12 | @ai-sdk/openai-compatible |
| infomaniak | Infomaniak | 可直接接入（OpenAI 兼容 API） | https://api.infomaniak.com/2/ai/${INFOMANIAK_PRODUCT_ID}/openai/v1 | INFOMANIAK_API_KEY, INFOMANIAK_PRODUCT_ID | 10 | @ai-sdk/openai-compatible |
| io-net | IO.NET | 可直接接入（OpenAI 兼容 API） | https://api.intelligence.io.solutions/api/v1 | IOINTELLIGENCE_API_KEY | 11 | @ai-sdk/openai-compatible |
| isoquant | Isoquant | 可直接接入（OpenAI 兼容 API） | https://api.isoquant.ai/v1 | ISOQUANT_API_KEY | 2 | @ai-sdk/openai-compatible |
| iteracompute | IteraCompute | 可直接接入（OpenAI 兼容 API） | https://api.iteracompute.com/v1 | ITERACOMPUTE_API_KEY | 22 | @ai-sdk/openai-compatible |
| jalapeno | Jalapeno Cloud | 可直接接入（OpenAI 兼容 API） | https://api.jalapeno-cloud.ai/v1 | JALAPENO_API_KEY | 17 | @ai-sdk/openai-compatible |
| jiekou | Jiekou.AI | 可直接接入（OpenAI 兼容 API） | https://api.jiekou.ai/openai | JIEKOU_API_KEY | 38 | @ai-sdk/openai-compatible |
| joingonka | JoinGonka | 可直接接入（OpenAI 兼容 API） | https://gate.joingonka.ai/v1 | JOINGONKA_API_KEY | 3 | @ai-sdk/openai-compatible |
| jzstoken | JZSTOKEN | 可直接接入（OpenAI 兼容 API） | https://jzstoken.com/api/v1 | JZSTOKEN_API_KEY | 22 | @ai-sdk/openai-compatible |
| keln | Keln | 可直接接入（OpenAI 兼容 API） | https://api.keln.ai/v1 | KELN_API_KEY | 12 | @ai-sdk/openai-compatible |
| kenari | Kenari | 可直接接入（OpenAI 兼容 API） | https://kenari.id/v1 | KENARI_API_KEY | 83 | @ai-sdk/openai-compatible |
| kimchi | Kimchi Inference | 可直接接入（OpenAI 兼容 API） | https://llm.kimchi.dev/openai/v1 | KIMCHI_API_KEY | 11 | @ai-sdk/openai-compatible |
| kimi-code-plan-cn | Kimi For Coding (kimi.com) | 可直接接入（OpenAI 兼容 API） | https://api.kimi.com/coding/v1 | KIMI_API_KEY | 6 | @ai-sdk/openai-compatible |
| kitani | Kitani | 可直接接入（OpenAI 兼容 API） | https://api.kitani.ai/v1 | KITANI_API_KEY | 9 | @ai-sdk/openai-compatible |
| klavo | Klavo AI | 可直接接入（OpenAI 兼容 API） | https://api.klavo.ru/v1 | KLAVO_API_KEY | 10 | @ai-sdk/openai-compatible |
| klokintegration | klokintegration.se | 可直接接入（OpenAI 兼容 API） | https://api-gw.klok.ipaas.se/proxy/kloker-key/v1 | KLOKINTEGRATION_API_KEY | 3 | @ai-sdk/openai-compatible |
| korouter | KoRouter | 可直接接入（OpenAI 兼容 API） | https://korouter.ai/v1 | KOROUTER_API_KEY | 19 | @ai-sdk/openai-compatible |
| kosmik | Kosmik Compute | 可直接接入（OpenAI 兼容 API） | https://api.koscompute.com/v1 | KOSMIK_API_KEY | 1 | @ai-sdk/openai-compatible |
| kuae-cloud-coding-plan | KUAE Cloud Coding Plan | 可直接接入（OpenAI 兼容 API） | https://coding-plan-endpoint.kuaecloud.net/v1 | KUAE_API_KEY | 1 | @ai-sdk/openai-compatible |
| kunavo | Kunavo | 可直接接入（OpenAI 兼容 API） | https://api.kunavo.com/v1 | KUNAVO_API_KEY | 19 | @ai-sdk/openai-compatible |
| liquid | Liquid Inference | 可直接接入（OpenAI 兼容 API） | https://router.inference.ai.exchange/v1 | LIQUID_API_KEY | 8 | @ai-sdk/openai-compatible |
| lithosai | LithosAI | 可直接接入（OpenAI 兼容 API） | https://api.lithosai.cloud/v1 | LITHOSAI_API_KEY | 3 | @ai-sdk/openai-compatible |
| llmgateway | DevPass (LLM Gateway) | 可直接接入（OpenAI 兼容 API） | https://api.llmgateway.io/v1 | LLMGATEWAY_API_KEY | 220 | @ai-sdk/openai-compatible |
| llmgateway-providers | LLM Gateway | 可直接接入（OpenAI 兼容 API） | https://api.llmgateway.io/v1 | LLMGATEWAY_API_KEY | 516 | @ai-sdk/openai-compatible |
| llmtr | LLMTR | 可直接接入（OpenAI 兼容 API） | https://llmtr.com/v1 | LLMTR_API_KEY | 23 | @ai-sdk/openai-compatible |
| logits | Logits | 可直接接入（OpenAI 兼容 API） | https://api.logits.com/v1 | LOGITS_API_KEY | 2 | @ai-sdk/openai-compatible |
| lowrouter | LowRouter | 可直接接入（OpenAI 兼容 API） | https://api.lowrouter.ai/v1 | LOWROUTER_API_KEY | 45 | @ai-sdk/openai-compatible |
| lucidquery | LucidQuery | 可直接接入（OpenAI 兼容 API） | https://api.lucidquery.com/v1 | LUCIDQUERY_API_KEY | 4 | @ai-sdk/openai-compatible |
| lyceum | Lyceum | 可直接接入（OpenAI 兼容 API） | https://api.lyceum.technology/openai/v1 | LYCEUM_API_KEY | 9 | @ai-sdk/openai-compatible |
| lynkr | Lynkr | 可直接接入（OpenAI 兼容 API） | http://127.0.0.1:8081/v1 | LYNKR_API_KEY | 1 | @ai-sdk/openai-compatible |
| mallard | Mallard AI | 可直接接入（OpenAI 兼容 API） | https://api.mallardai.co.uk/v1 | MALLARD_API_KEY | 1 | @ai-sdk/openai-compatible |
| meganova | Meganova | 可直接接入（OpenAI 兼容 API） | https://api.meganova.ai/v1 | MEGANOVA_API_KEY | 18 | @ai-sdk/openai-compatible |
| melious | Melious | 可直接接入（OpenAI 兼容 API） | https://api.melious.ai/v1 | MELIOUS_API_KEY | 8 | @ai-sdk/openai-compatible |
| meragpt | meraGPT | 可直接接入（OpenAI 兼容 API） | https://meragpt.com/v1 | MERAGPT_API_KEY | 1 | @ai-sdk/openai-compatible |
| merge-gateway | Merge Gateway | 可直接接入（OpenAI 兼容 API） | https://api-gateway.merge.dev/v1/ai-sdk | MERGE_GATEWAY_API_KEY | 215 | merge-gateway-ai-sdk-provider |
| meta | Meta | 可直接接入（OpenAI 兼容 API） | https://api.meta.ai/v1 | META_MODEL_API_KEY | 7 | @ai-sdk/openai |
| minimax-cn-coding-plan | MiniMax Token Plan (minimax.cn) | 可直接接入（OpenAI 兼容 API） | https://api.minimax.cn/anthropic/v1 | MINIMAX_API_KEY | 9 | @ai-sdk/anthropic |
| minimax-coding-plan | MiniMax Token Plan (minimax.io) | 可直接接入（OpenAI 兼容 API） | https://api.minimax.io/anthropic/v1 | MINIMAX_API_KEY | 9 | @ai-sdk/anthropic |
| mixlayer | Mixlayer | 可直接接入（OpenAI 兼容 API） | https://models.mixlayer.ai/v1 | MIXLAYER_API_KEY | 5 | @ai-sdk/openai-compatible |
| moark | Moark | 可直接接入（OpenAI 兼容 API） | https://moark.com/v1 | MOARK_API_KEY | 8 | @ai-sdk/openai-compatible |
| modal | Modal | 可直接接入（OpenAI 兼容 API） | https://inference.us-west.modal.direct/v1 | MODAL_PROXY_TOKEN | 10 | @ai-sdk/openai-compatible |
| model-oracle-ai | Model Oracle AI | 可直接接入（OpenAI 兼容 API） | https://api.modeloracle.com/api/v1 | MODEL_ORACLE_API_KEY | 14 | @ai-sdk/openai-compatible |
| modelis | Modelis | 可直接接入（OpenAI 兼容 API） | https://modelishub.com/v1 | MODELIS_API_KEY | 9 | @ai-sdk/openai-compatible |
| modular | Modular | 可直接接入（OpenAI 兼容 API） | https://api.modular.com/v1 | MODULAR_API_KEY | 8 | @ai-sdk/openai-compatible |
| moneo | Moneo | 可直接接入（OpenAI 兼容 API） | https://api.moneo.one/v1 | MONEO_API_KEY | 9 | @ai-sdk/openai-compatible |
| moonshotai | Moonshot AI | 可直接接入（OpenAI 兼容 API） | https://api.moonshot.ai/v1 | MOONSHOT_API_KEY | 6 | @ai-sdk/openai-compatible |
| moonshotai-cn | Moonshot AI (China) | 可直接接入（OpenAI 兼容 API） | https://api.moonshot.cn/v1 | MOONSHOT_API_KEY | 6 | @ai-sdk/openai-compatible |
| morph | Morph | 可直接接入（OpenAI 兼容 API） | https://api.morphllm.com/v1 | MORPH_API_KEY | 13 | @ai-sdk/openai-compatible |
| munito | Munito AI | 可直接接入（OpenAI 兼容 API） | https://api.munito.ai/inference/v1 | MUNITO_API_KEY | 5 | @ai-sdk/openai-compatible |
| munito-eu | Munito AI (EU) | 可直接接入（OpenAI 兼容 API） | https://api.eu.munito.ai/inference/v1 | MUNITO_API_KEY | 4 | @ai-sdk/openai-compatible |
| nan | NaN | 可直接接入（OpenAI 兼容 API） | https://api.nan.builders/v1 | NAN_API_KEY | 11 | @ai-sdk/openai-compatible |
| nano-gpt | NanoGPT | 可直接接入（OpenAI 兼容 API） | https://nano-gpt.com/api/v1 | NANO_GPT_API_KEY | 606 | @ai-sdk/openai-compatible |
| nearai | NEAR AI Cloud | 可直接接入（OpenAI 兼容 API） | https://cloud-api.near.ai/v1 | NEARAI_API_KEY | 61 | @ai-sdk/openai-compatible |
| neon | Neon | 可直接接入（OpenAI 兼容 API） | ${NEON_AI_GATEWAY_BASE_URL}/v1 | NEON_AI_GATEWAY_BASE_URL, NEON_AI_GATEWAY_TOKEN | 57 | @ai-sdk/openai-compatible |
| neosmith | NeoSmith | 可直接接入（OpenAI 兼容 API） | https://router.neosmith.ai/v1 | NEOSMITH_API_KEY | 4 | @ai-sdk/openai |
| neuralwatt | Neuralwatt | 可直接接入（OpenAI 兼容 API） | https://api.neuralwatt.com/v1 | NEURALWATT_API_KEY | 23 | @ai-sdk/openai-compatible |
| nodecode | Nodecode | 可直接接入（OpenAI 兼容 API） | https://api.nodecode.ai/v1 | NODECODE_API_KEY | 1 | @ai-sdk/openai-compatible |
| nokeep | nokeep | 可直接接入（OpenAI 兼容 API） | https://nokeep.ai/v1 | NOKEEP_API_KEY | 3 | @ai-sdk/openai-compatible |
| nova | Nova | 可直接接入（OpenAI 兼容 API） | https://api.nova.amazon.com/v1 | NOVA_API_KEY | 2 | @ai-sdk/openai-compatible |
| novita-ai | Novita AI | 可直接接入（OpenAI 兼容 API） | https://api.novita.ai/openai | NOVITA_API_KEY | 73 | @ai-sdk/openai-compatible |
| oathbreaker | Oathbreaker AI | 可直接接入（OpenAI 兼容 API） | https://oathbreaker.ai/v1 | OATHBREAKER_API_KEY | 5 | @ai-sdk/openai-compatible |
| obscurify | Obscurify.ai | 可直接接入（OpenAI 兼容 API） | https://obscurify.ai/v1 | OBSCURIFY_API_KEY | 15 | @ai-sdk/openai-compatible |
| oci | OCI Generative AI | 可直接接入（OpenAI 兼容 API） | https://inference.generativeai.us-chicago-1.oci.oraclecloud.com/openai/v1 | OCI_GENAI_API_KEY | 10 | @ai-sdk/openai-compatible |
| ofox | Ofox | 可直接接入（OpenAI 兼容 API） | https://api.ofox.ai/v1 | OFOX_API_KEY | 101 | @ai-sdk/openai-compatible |
| opencode | OpenCode | 可直接接入（OpenAI 兼容 API） | https://opencode.ai/inference/openai/v1 | OPENCODE_API_KEY | 146 | @ai-sdk/openai-compatible |
| openreason | OpenReason | 可直接接入（OpenAI 兼容 API） | https://api.openreason.app/v1 | OPENREASON_API_KEY | 3 | @ai-sdk/openai-compatible |
| opper | Opper | 可直接接入（OpenAI 兼容 API） | https://api.opper.ai/v3/compat | OPPER_API_KEY | 54 | @ai-sdk/openai-compatible |
| orcarouter | OrcaRouter | 可直接接入（OpenAI 兼容 API） | https://api.orcarouter.ai/v1 | ORCAROUTER_API_KEY | 136 | @ai-sdk/openai-compatible |
| outerlabs | Outer Labs | 可直接接入（OpenAI 兼容 API） | https://api.outerlabs.ai/v1 | OUTERLABS_API_KEY | 18 | @ai-sdk/openai-compatible |
| ovhcloud | OVHcloud AI Endpoints | 可直接接入（OpenAI 兼容 API） | https://oai.endpoints.kepler.ai.cloud.ovh.net/v1 | OVHCLOUD_API_KEY | 19 | @ai-sdk/openai-compatible |
| paraloncloud | ParalonCloud | 可直接接入（OpenAI 兼容 API） | https://paraloncloud.com/v1 | PARALONCLOUD_API_KEY | 1 | @ai-sdk/openai-compatible |
| pareto | Pareto Inference | 可直接接入（OpenAI 兼容 API） | https://api.paretoinference.com/v1 | PARETO_API_KEY | 2 | @ai-sdk/openai-compatible |
| pendra | Pendra | 可直接接入（OpenAI 兼容 API） | https://api.pendra.ai/api/v1 | PENDRA_API_KEY | 6 | @ai-sdk/openai-compatible |
| perplexity-agent | Perplexity Agent | 可直接接入（OpenAI 兼容 API） | https://api.perplexity.ai/v1 | PERPLEXITY_API_KEY | 48 | @ai-sdk/openai |
| phala | Phala | 可直接接入（OpenAI 兼容 API） | https://inference.phala.com/v1 | PHALA_AI_API_KEY | 19 | @ai-sdk/openai-compatible |
| phase | Phase Router | 可直接接入（OpenAI 兼容 API） | https://router.phase.xyz/v1 | PHASE_API_KEY | 2 | @ai-sdk/openai-compatible |
| pioneer | Pioneer | 可直接接入（OpenAI 兼容 API） | https://api.fastino.ai/v1 | PIONEER_API_KEY | 12 | @ai-sdk/openai-compatible |
| poe | Poe | 可直接接入（OpenAI 兼容 API） | https://api.poe.com/v1 | POE_API_KEY | 139 | @ai-sdk/openai-compatible |
| poolside | Poolside | 可直接接入（OpenAI 兼容 API） | https://inference.poolside.ai/v1 | POOLSIDE_API_KEY | 3 | @ai-sdk/openai-compatible |
| powerspring | Powerspring | 可直接接入（OpenAI 兼容 API） | https://api.powerspring.eu/v1 | POWERSPRING_API_KEY | 7 | @ai-sdk/openai-compatible |
| primalabs | PrimaLabs | 可直接接入（OpenAI 兼容 API） | https://api.primalabs.ai/v1 | PRIMALABS_API_KEY | 6 | @ai-sdk/openai-compatible |
| prime | Prime Inference | 可直接接入（OpenAI 兼容 API） | https://api.pinference.ai/api/v1 | PRIME_API_KEY | 75 | @ai-sdk/openai-compatible |
| privatemode-ai | Privatemode | 可直接接入（OpenAI 兼容 API） | http://localhost:8080/v1 | PRIVATEMODE_API_KEY | 9 | @ai-sdk/openai-compatible |
| proxystacks | ProxyStacks Relay | 可直接接入（OpenAI 兼容 API） | https://proxystacks.com/v1 | RELAY_API_KEY | 4 | @ai-sdk/openai-compatible |
| qihang-ai | QiHang | 可直接接入（OpenAI 兼容 API） | https://api.qhaigc.net/v1 | QIHANG_API_KEY | 5 | @ai-sdk/openai-compatible |
| qiniu-ai | Qiniu | 可直接接入（OpenAI 兼容 API） | https://api.qnaigc.com/v1 | QINIU_API_KEY | 45 | @ai-sdk/openai-compatible |
| rayline | Rayline | 可直接接入（OpenAI 兼容 API） | https://api.rayline.ai/v1 | RAYLINE_API_KEY | 2 | @ai-sdk/anthropic |
| reflection | Reflection | 可直接接入（OpenAI 兼容 API） | https://api.reflection.ai/openai/v1 | REFLECTION_API_KEY | 1 | @ai-sdk/openai-compatible |
| refuseless | Refuseless | 可直接接入（OpenAI 兼容 API） | https://api.refuseless.com/v1 | REFUSELESS_API_KEY | 5 | @ai-sdk/openai-compatible |
| regolo-ai | Regolo AI | 可直接接入（OpenAI 兼容 API） | https://api.regolo.ai/v1 | REGOLO_API_KEY | 15 | @ai-sdk/openai-compatible |
| requesty | Requesty | 可直接接入（OpenAI 兼容 API） | https://router.requesty.ai/v1 | REQUESTY_API_KEY | 208 | @ai-sdk/openai-compatible |
| routing-run | routing.run | 可直接接入（OpenAI 兼容 API） | https://api.routing.run/v1 | ROUTING_RUN_API_KEY | 3 | @ai-sdk/openai-compatible |
| ruapi | RuAPI | 可直接接入（OpenAI 兼容 API） | https://www.ruapi.ai/v1 | RUAPI_API_KEY | 10 | @ai-sdk/openai-compatible |
| runcrate | Runcrate | 可直接接入（OpenAI 兼容 API） | https://api.runcrate.ai/v1 | RUNCRATE_API_KEY | 11 | @ai-sdk/openai-compatible |
| runinfra | RunInfra | 可直接接入（OpenAI 兼容 API） | https://api.runinfra.ai/v1 | RUNINFRA_GATEWAY_KEY | 9 | @ai-sdk/openai-compatible |
| sagg | SAGG | 可直接接入（OpenAI 兼容 API） | https://api.privatedeskai.com/v1 | SAGG_API_KEY | 1 | @ai-sdk/openai-compatible |
| sakana | Sakana AI | 可直接接入（OpenAI 兼容 API） | https://api.sakana.ai/v1 | SAKANA_API_KEY | 4 | @ai-sdk/openai-compatible |
| sambanova | SambaNova | 可直接接入（OpenAI 兼容 API） | https://api.sambanova.ai/v1 | SAMBANOVA_API_KEY | 4 | @ai-sdk/openai-compatible |
| sandbase | SandBase | 可直接接入（OpenAI 兼容 API） | https://api.sandbase.ai/v1 | SANDBASE_API_KEY | 10 | @ai-sdk/openai-compatible |
| sarvam | Sarvam AI | 可直接接入（OpenAI 兼容 API） | https://api.sarvam.ai/v2 | SARVAM_API_KEY | 7 | @ai-sdk/openai-compatible |
| scaleway | Scaleway | 可直接接入（OpenAI 兼容 API） | https://api.scaleway.ai/v1 | SCALEWAY_API_KEY | 17 | @ai-sdk/openai-compatible |
| scnet-token-plan | SCNet Token Plan | 可直接接入（OpenAI 兼容 API） | https://api.scnet.cn/api/llm/v1 | SCNET_API_KEY | 19 | @ai-sdk/openai-compatible |
| scx-ai | SCX.ai | 可直接接入（OpenAI 兼容 API） | https://api.scx.ai/v1 | SCX_API_KEY | 12 | @ai-sdk/openai-compatible |
| sensenova | SenseNova (China) | 可直接接入（OpenAI 兼容 API） | https://token.sensenova.cn/v1 | SENSENOVA_API_KEY | 6 | @ai-sdk/openai-compatible |
| siliconflow-cn | SiliconFlow (China) | 可直接接入（OpenAI 兼容 API） | https://api.siliconflow.cn/v1 | SILICONFLOW_CN_API_KEY | 39 | @ai-sdk/openai-compatible |
| snowflake-cortex | Snowflake Cortex | 可直接接入（OpenAI 兼容 API） | https://${SNOWFLAKE_ACCOUNT}.snowflakecomputing.com/api/v2/cortex/v1 | SNOWFLAKE_ACCOUNT, SNOWFLAKE_CORTEX_PAT | 25 | @ai-sdk/openai-compatible |
| sokkan | SOKKAN Router | 可直接接入（OpenAI 兼容 API） | https://router.sokkan.ch/v1 | SOKKAN_API_KEY | 4 | @ai-sdk/openai-compatible |
| sparrowcodes | SparrowCodes | 可直接接入（OpenAI 兼容 API） | https://api.sparrowcodes.com/v1 | SPARROWCODES_API_KEY | 19 | @ai-sdk/openai-compatible |
| stackit | STACKIT | 可直接接入（OpenAI 兼容 API） | https://api.openai-compat.model-serving.eu01.onstackit.cloud/v1 | STACKIT_API_KEY | 7 | @ai-sdk/openai-compatible |
| standardcompute | Standard Compute | 可直接接入（OpenAI 兼容 API） | https://api.stdcmpt.com/v1 | STANDARDCOMPUTE_API_KEY | 36 | @ai-sdk/openai-compatible |
| steadyrouter | SteadyRouter | 可直接接入（OpenAI 兼容 API） | https://api.steadyrouter.com/v1 | STEADYROUTER_API_KEY | 20 | @ai-sdk/openai-compatible |
| stepfun-ai | StepFun (Global) | 可直接接入（OpenAI 兼容 API） | https://api.stepfun.ai/v1 | STEPFUN_API_KEY | 9 | @ai-sdk/openai-compatible |
| stepfun-ai-step-plan | StepFun Step Plan (Global) | 可直接接入（OpenAI 兼容 API） | https://api.stepfun.ai/step_plan/v1 | STEPFUN_API_KEY | 5 | @ai-sdk/openai-compatible |
| stepfun-step-plan | StepFun Step Plan (China) | 可直接接入（OpenAI 兼容 API） | https://api.stepfun.com/step_plan/v1 | STEPFUN_API_KEY | 7 | @ai-sdk/openai-compatible |
| stepping-stone | stepping stone AG | 可直接接入（OpenAI 兼容 API） | https://llm.stoney-cloud.com/v1 | STONEY_API_KEY | 15 | @ai-sdk/openai-compatible |
| subconscious | Subconscious | 可直接接入（OpenAI 兼容 API） | https://api.subconscious.dev/v1 | SUBCONSCIOUS_API_KEY | 2 | @ai-sdk/anthropic |
| submodel | submodel | 可直接接入（OpenAI 兼容 API） | https://llm.submodel.ai/v1 | SUBMODEL_INSTAGEN_ACCESS_KEY | 9 | @ai-sdk/openai-compatible |
| superbot-gg | superbot | 可直接接入（OpenAI 兼容 API） | https://api.superbot.gg/v1 | SUPERBOT_API_KEY | 2 | @ai-sdk/openai-compatible |
| synthorai | Synthorai | 可直接接入（OpenAI 兼容 API） | https://synthorai.io/v1 | SYNTHORAI_API_KEY | 12 | @ai-sdk/openai-compatible |
| teamorouter | TeamoRouter | 可直接接入（OpenAI 兼容 API） | https://api.teamorouter.com/v1 | TEAMOROUTER_API_KEY | 10 | @ai-sdk/openai-compatible |
| teapot-router | Teapot Router | 可直接接入（OpenAI 兼容 API） | https://api.teapotrouter.com/v1 | TEAPOT_ROUTER_API_KEY | 7 | @ai-sdk/openai-compatible |
| tencent-coding-plan | Tencent Coding Plan (China) | 可直接接入（OpenAI 兼容 API） | https://api.lkeap.cloud.tencent.com/coding/v3 | TENCENT_CODING_PLAN_API_KEY | 1 | @ai-sdk/openai-compatible |
| tencent-token-plan | Tencent Token Plan | 可直接接入（OpenAI 兼容 API） | https://tokenhub.tencentmaas.com/plan/v3 | TENCENT_TOKEN_PLAN_API_KEY | 22 | @ai-sdk/openai-compatible |
| tencent-token-plan-intl | Tencent Token Plan (International) | 可直接接入（OpenAI 兼容 API） | https://tokenhub-intl.tencentcloudmaas.com/plan/v3 | TENCENT_TOKEN_PLAN_API_KEY | 13 | @ai-sdk/openai-compatible |
| tencent-tokenhub | Tencent TokenHub | 可直接接入（OpenAI 兼容 API） | https://tokenhub.tencentmaas.com/v1 | TENCENT_TOKENHUB_API_KEY | 26 | @ai-sdk/openai-compatible |
| tensorx | TensorX | 可直接接入（OpenAI 兼容 API） | https://api.tensorx.ai/v1 | TENSORX_API_KEY | 25 | @ai-sdk/openai-compatible |
| tenstorrent | Tenstorrent | 可直接接入（OpenAI 兼容 API） | https://console.tenstorrent.com/v1 | TENSTORRENT_API_KEY | 4 | @ai-sdk/openai-compatible |
| the-grid-ai | The Grid AI | 可直接接入（OpenAI 兼容 API） | https://api.thegrid.ai/v1 | THEGRID_API_KEY | 17 | @ai-sdk/openai-compatible |
| therouter | TheRouter | 可直接接入（OpenAI 兼容 API） | https://api.therouter.ai/v1 | THEROUTER_API_KEY | 1 | @ai-sdk/openai-compatible |
| thinkingmachines | Thinking Machines | 可直接接入（OpenAI 兼容 API） | https://tinker.thinkingmachines.dev/services/tinker-prod/anthropic/api/v1 | TINKER_API_KEY | 40 | @ai-sdk/anthropic |
| tinfoil | Tinfoil | 可直接接入（OpenAI 兼容 API） | https://inference.tinfoil.sh/v1 | TINFOIL_API_KEY | 9 | @ai-sdk/openai-compatible |
| toapis | ToAPIs | 可直接接入（OpenAI 兼容 API） | https://toapis.com/v1 | TOAPIS_API_KEY | 3 | @ai-sdk/openai-compatible |
| tokengo | TokenGo | 可直接接入（OpenAI 兼容 API） | https://api.tokengo.com/v1 | TOKENGO_API_KEY | 13 | @ai-sdk/openai-compatible |
| tokenharbor | Token Harbor | 可直接接入（OpenAI 兼容 API） | https://tokenharbor.ai/v1 | TOKENHARBOR_API_KEY | 91 | @ai-sdk/openai-compatible |
| tokenify | Tokenify | 可直接接入（OpenAI 兼容 API） | https://api.tokenify.dev/v1 | TOKENIFY_API_KEY | 5 | @ai-sdk/openai-compatible |
| tokenlab | TokenLab | 可直接接入（OpenAI 兼容 API） | https://api.tokenlab.sh/v1 | TOKENLAB_API_KEY | 1 | @ai-sdk/openai-compatible |
| tokenrouter | TokenRouter | 可直接接入（OpenAI 兼容 API） | https://api.tokenrouter.com/v1 | TOKENROUTER_API_KEY | 1 | @ai-sdk/openai-compatible |
| tokenwatt | TokenWatt | 可直接接入（OpenAI 兼容 API） | https://api.tokenwatt.io/v1 | TOKENWATT_API_KEY | 1 | @ai-sdk/openai-compatible |
| trustedrouter | TrustedRouter | 可直接接入（OpenAI 兼容 API） | https://api.trustedrouter.com/v1 | TRUSTEDROUTER_API_KEY | 7 | @ai-sdk/openai-compatible |
| trustedtokens | TrustedTokens | 可直接接入（OpenAI 兼容 API） | https://api.trustedtokens.eu/v1 | TRUSTEDTOKENS_API_KEY | 10 | @ai-sdk/openai-compatible |
| umans-ai | Umans AI | 可直接接入（OpenAI 兼容 API） | https://api.code.umans.ai/v1 | UMANS_AI_API_KEY | 9 | @ai-sdk/openai-compatible |
| unbiased | Pareto by Unbiased | 可直接接入（OpenAI 兼容 API） | https://api.unbiased.ai/v1 | UNBIASED_API_KEY | 1 | @ai-sdk/openai-compatible |
| uncensuredai | UncensuredAI | 可直接接入（OpenAI 兼容 API） | https://uncensuredai.com/v1 | UNCENSURED_API_KEY | 3 | @ai-sdk/openai-compatible |
| unorouter | UnoRouter | 可直接接入（OpenAI 兼容 API） | https://api.unorouter.com/v1 | UNOROUTER_API_KEY | 14 | @ai-sdk/openai-compatible |
| unrestricted | Unrestricted | 可直接接入（OpenAI 兼容 API） | https://api.unrestricted.sh/v1 | UNRESTRICTED_API_KEY | 3 | @ai-sdk/openai-compatible |
| uplinkswitch | UplinkSwitch | 可直接接入（OpenAI 兼容 API） | https://api.uplinkswitch.com/v1 | UPLINKSWITCH_API_KEY | 12 | @ai-sdk/openai-compatible |
| upstage | Upstage | 可直接接入（OpenAI 兼容 API） | https://api.upstage.ai/v1/solar | UPSTAGE_API_KEY | 2 | @ai-sdk/openai-compatible |
| vancine | Vancine | 可直接接入（OpenAI 兼容 API） | https://vancine.com/v1 | VANCINE_API_KEY | 8 | @ai-sdk/openai-compatible |
| verda | Verda | 可直接接入（OpenAI 兼容 API） | https://inference.verda.com/v1 | VERDA_INFERENCE_API_KEY | 2 | @ai-sdk/openai-compatible |
| vispark | Vispark | 可直接接入（OpenAI 兼容 API） | https://api.lab.vispark.in/v1 | VISPARK_LAB_API_KEY | 3 | @ai-sdk/openai-compatible |
| vivgrid | Vivgrid | 可直接接入（OpenAI 兼容 API） | https://api.vivgrid.com/v1 | VIVGRID_API_KEY | 33 | @ai-sdk/openai |
| volcengine-coding-plan | Volcengine Ark Coding Plan | 可直接接入（OpenAI 兼容 API） | https://ark.cn-beijing.volces.com/api/coding/v3 | ARK_CODING_PLAN_API_KEY | 14 | @ai-sdk/openai-compatible |
| vultr | Vultr | 可直接接入（OpenAI 兼容 API） | https://api.vultrinference.com/v1 | VULTR_API_KEY | 9 | @ai-sdk/openai-compatible |
| wafer.ai | Wafer | 可直接接入（OpenAI 兼容 API） | https://pass.wafer.ai/v1 | WAFER_API_KEY | 11 | @ai-sdk/openai-compatible |
| wallaby | Wallaby | 可直接接入（OpenAI 兼容 API） | https://api.wallabytoken.com/v1 | WALLABY_API_KEY | 3 | @ai-sdk/openai-compatible |
| wally | Wally | 可直接接入（OpenAI 兼容 API） | https://inference.runanywhere.ai/v1 | WALLY_API_KEY | 9 | @ai-sdk/openai-compatible |
| wandb | CoreWeave | 可直接接入（OpenAI 兼容 API） | https://api.inference.wandb.ai/v1 | WANDB_API_KEY | 24 | @ai-sdk/openai-compatible |
| watt | Watt Cloud | 可直接接入（OpenAI 兼容 API） | https://api.watt-cloud.com/v1 | WATT_API_KEY | 18 | @ai-sdk/openai-compatible |
| xiaomi-token-plan-ams | Xiaomi Token Plan (Europe) | 可直接接入（OpenAI 兼容 API） | https://token-plan-ams.xiaomimimo.com/v1 | XIAOMI_API_KEY | 2 | @ai-sdk/openai-compatible |
| xiaomi-token-plan-cn | Xiaomi Token Plan (China) | 可直接接入（OpenAI 兼容 API） | https://token-plan-cn.xiaomimimo.com/v1 | XIAOMI_API_KEY | 2 | @ai-sdk/openai-compatible |
| xiaomi-token-plan-sgp | Xiaomi Token Plan (Singapore) | 可直接接入（OpenAI 兼容 API） | https://token-plan-sgp.xiaomimimo.com/v1 | XIAOMI_API_KEY | 2 | @ai-sdk/openai-compatible |
| xpersona | Xpersona | 可直接接入（OpenAI 兼容 API） | https://www.xpersona.co/v1 | XPERSONA_API_KEY | 13 | @ai-sdk/openai-compatible |
| xxapi | xxapi | 可直接接入（OpenAI 兼容 API） | https://xxapi.ai/v1 | XXAPI_API_KEY | 16 | @ai-sdk/openai-compatible |
| zai-coding-plan | Z.AI Coding Plan | 可直接接入（OpenAI 兼容 API） | https://api.z.ai/api/coding/paas/v4 | ZHIPU_API_KEY | 8 | @ai-sdk/openai-compatible |
| zeldoc | Zeldoc | 可直接接入（OpenAI 兼容 API） | https://api.zeldoc.ai/v1 | ZELDOC_API_KEY | 1 | @ai-sdk/openai-compatible |
| zenifra | Zenifra | 可直接接入（OpenAI 兼容 API） | https://ai.zenifra.com/v1 | ZENIFRA_AI_API_KEY, ZENIFRA_AI_KEY | 13 | @ai-sdk/openai-compatible |
| zenmux | ZenMux | 可直接接入（OpenAI 兼容 API） | https://zenmux.ai/api/v1 | ZENMUX_API_KEY | 99 | @ai-sdk/openai-compatible |
| zerogpu | ZeroGPU | 可直接接入（OpenAI 兼容 API） | https://api.zerogpu.ai/v1 | ZEROGPU_API_KEY | 9 | @ai-sdk/openai-compatible |
| zhipuai | Zhipu AI | 可直接接入（OpenAI 兼容 API） | https://open.bigmodel.cn/api/paas/v4 | ZHIPU_API_KEY | 19 | @ai-sdk/openai-compatible |
| zhipuai-coding-plan | Zhipu AI Coding Plan | 可直接接入（OpenAI 兼容 API） | https://open.bigmodel.cn/api/coding/paas/v4 | ZHIPU_API_KEY | 3 | @ai-sdk/openai-compatible |
| zro | Zro | 可直接接入（OpenAI 兼容 API） | https://zro.moonmath.ai/v1 | ZRO_API_KEY | 5 | @ai-sdk/openai-compatible |

## 三、需补默认端点

| ID | 名称 | 状态 | 端点 | 鉴权环境变量 | 模型数 | 协议(npm) |
|---|---|---|---|---|---:|---|
| azure-cognitive-services | Azure Cognitive Services | 需补默认端点（官方 SDK） |  | AZURE_COGNITIVE_SERVICES_RESOURCE_NAME, AZURE_COGNITIVE_SERVICES_API_KEY | 101 | @ai-sdk/azure |
| cerebras | Cerebras | 需补默认端点（官方 SDK） |  | CEREBRAS_API_KEY | 2 | @ai-sdk/cerebras |
| cohere | Cohere | 需补默认端点（官方 SDK） |  | COHERE_API_KEY | 19 | @ai-sdk/cohere |
| deepinfra | Deep Infra | 需补默认端点（官方 SDK） |  | DEEPINFRA_API_KEY | 80 | @ai-sdk/deepinfra |
| perplexity | Perplexity | 需补默认端点（官方 SDK） |  | PERPLEXITY_API_KEY | 4 | @ai-sdk/perplexity |
| qvac | QVAC | 需补默认端点（官方 SDK） |  | QVAC_API_KEY | 8 | @qvac/ai-sdk-provider |
| salad-cloud | SaladCloud AI Gateway | 需补默认端点（官方 SDK） |  | SALAD_CLOUD_API_KEY | 1 | @saladtechnologies-oss/ai-sdk-provider |
| togetherai | Together AI | 需补默认端点（官方 SDK） |  | TOGETHER_API_KEY | 26 | @ai-sdk/togetherai |
| venice | Venice AI | 需补默认端点（官方 SDK） |  | VENICE_API_KEY | 131 | venice-ai-sdk-provider |

## 四、账号授权类

| ID | 名称 | 状态 | 端点 | 鉴权环境变量 | 模型数 | 协议(npm) |
|---|---|---|---|---|---:|---|
| cloudcode | CloudCode.ONE | 账号授权类（需 OAuth/订阅登录） | https://api.cloudcode.one/v1 | CLOUDCODE_API_KEY | 5 | @ai-sdk/openai-compatible |
| github-copilot | GitHub Copilot | 账号授权类（需 OAuth/订阅登录） | https://api.githubcopilot.com | COPILOT_GITHUB_TOKEN | 33 | @ai-sdk/openai-compatible |
| kimi-code-plan-global | Kimi For Coding (kimi.ai) | 账号授权类（需 OAuth/订阅登录） | https://api.kimi.ai/coding/v1 | KIMI_API_KEY | 6 | @ai-sdk/openai-compatible |
| umans-ai-coding-plan | Umans AI Coding Plan | 账号授权类（需 OAuth/订阅登录） | https://api.code.umans.ai/v1 | UMANS_AI_CODING_PLAN_API_KEY | 10 | @ai-sdk/openai-compatible |

## 五、需适配（签名/网关协议）

| ID | 名称 | 状态 | 端点 | 鉴权环境变量 | 模型数 | 协议(npm) |
|---|---|---|---|---|---:|---|
| amazon-bedrock | Amazon Bedrock | 需适配（签名/网关协议） |  | AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, AWS_REGION, AWS_BEARER_TOKEN_BEDROCK | 213 | @ai-sdk/amazon-bedrock |
| cloudflare-ai-gateway | Cloudflare AI Gateway | 需适配（签名/网关协议） |  | CLOUDFLARE_API_TOKEN, CLOUDFLARE_ACCOUNT_ID, CLOUDFLARE_GATEWAY_ID | 86 | ai-gateway-provider |
| gitlab | GitLab Duo | 需适配（签名/网关协议） |  | GITLAB_TOKEN | 28 | gitlab-ai-provider |
| google-vertex-anthropic | Vertex (Anthropic) | 需适配（签名/网关协议） |  | GOOGLE_VERTEX_PROJECT, GOOGLE_VERTEX_LOCATION, GOOGLE_APPLICATION_CREDENTIALS | 17 | @ai-sdk/google-vertex/anthropic |
| sap-ai-core | SAP AI Core | 需适配（签名/网关协议） |  | AICORE_SERVICE_KEY | 44 | @jerome-benoit/sap-ai-provider-v2 |
| watsonx | watsonx.ai | 需适配（签名/网关协议） |  | WATSONX_AI_APIKEY, WATSONX_AI_PROJECT_ID | 5 | watsonx-ai-provider |

## 六、项目有但 magpie 目录里没有的预设

aigocode, antigravity, autoclaw, baidu-qianfan, bailian-decision, bailian-token-plan, bedrock, bedrock-mantle, cherryin, clinepass, cloudflare-jev, codearts, commandcode-plan, cursor, devin, dumate, factory, fireworks, fireworks-nexus, gpustack, grok, groq-gpt-oss-120b, groq-llama-3.3-70b, huaweicloud, hunyuan-lite, id, kimi-code, kimi-code-cn, kiro, loomy, meoo, mimo-app, minimax-cn-official, minimax-official, mlx-serve, modelscope-qwen-image, modelscope-qwen3.5-27b, modelscope-qwen3.5-35b, moonshot, moonshot-cn, nous, nvidia-deepseek-r1, nvidia-llama-3.2-11b-vision, nvidia-nemotron-super-49b, officeace, ollama, omlx, opencode-zen, openrouter-deepseek-r1-free, openrouter-gemini-flash-free, openrouter-llama-3.3-70b-free, openrouter-qwen3-235b-free, pipellm, providerID, qianfan-ernie-3.5-8k, qianfan-ernie-speed-8k, qoder, qoder-global, qwen, qwen-cn, qwen-decision, qwen-token-plan, qwen_office, qwencloud, qwencloud-token-plan, raccoon, remote-magpie, silicon-deepseek-ocr, silicon-deepseek-r1-7b, silicon-glm-4-9b, silicon-glm-4.1v-9b, silicon-qwen3-8b, spark-lite, stepfun-cn, tencent-cloud, together, trae, typesafe, vercel-jev, volcengine-decision, voyage, workbuddy, workbuddy-ai, xfyun, yylx, zcode, zed, zhipu, zhipu-cogvideox-flash, zhipu-cogview-3-flash, zhipu-glm-4.1v-thinking-flash, zhipu-glm-4.6v-flash, zhipu-glm-4.7-flash, zhipu-glm-4v-flash

> 说明：magpie 的 `internal/provider/presets.go` 仍是 71 条，与项目 `presets_magpie.go` 完全一致（仅 minimax/minimax-cn 为避免与账号渠道撞名加了 `-official` 后缀）。本清单的增量来自 catalog 的 326 个模型目录上游。
