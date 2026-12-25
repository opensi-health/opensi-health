package web

// The error names a provider gives in its own documentation. Each meaning and
// suggestion is quoted from the page named as its source, read on the date
// given; nothing here is from memory. A sentence that only points to another
// page is left out, as its link is not here, and [brackets] hold our word for
// a provider's "us" or "our". Do is empty where no
// suggestion is quoted here, which does not say that the page has none. Only a provider with a table here has an errors page that says
// something of its own, and only those are in the sitemap.

// providerErrors is one provider's error table and where it was read.
type providerErrors struct {
	Source, Page, Read string
	// Note is what a reader has to know about the table as a whole.
	Note string
	// Title is what the page's title says in place of "what each code means".
	Title string
	// Rest is true where the page named as the source covers one code only:
	// the standard meaning of the others then stands under the table.
	Rest bool
	// Messages is true for an app that shows its errors as messages: a row is
	// then a message under the name its page gives it, with the HTTP status
	// where the message has one.
	Messages bool
	Codes    []ErrorCode
}

// ownError is one row: the HTTP status, the provider's name for the error,
// what its page says it means and what it says to do. A row takes no side: a
// status does not say whose fault a provider's error is (a 504 can be the
// caller's own deadline, a 502 an upstream provider).
func ownError(code, name, means, do string) ErrorCode {
	return ErrorCode{Code: code, Name: name, Means: means, Do: do}
}

var ownErrors = map[string]providerErrors{
	"anthropic": {
		Source: "https://platform.claude.com/docs/en/api/errors", Page: "Claude API errors", Read: "22 December 2026",
		Codes: []ErrorCode{
			ownError("400", "invalid_request_error", "There’s an issue with the format or content of your request. The API might also use this error type for other 4XX status codes not listed in this section.", ""),
			ownError("401", "authentication_error", "There’s an issue with your credential (for example, an API key that’s malformed, revoked, or expired; see Key expiration).", ""),
			ownError("402", "billing_error", "There’s an issue with your billing or payment information.", "Check your payment details in the Claude Console, or in AWS Marketplace if you’re using Claude Platform on AWS."),
			ownError("403", "permission_error", "Your API key does not have permission to use the specified resource.", "Check your organization’s access and workspace settings in the Claude Console."),
			ownError("404", "not_found_error", "The requested resource was not found.", "Check the endpoint path and any resource IDs in the request URL."),
			ownError("409", "conflict_error", "The request conflicts with the current state of a resource. For example, the resource was modified concurrently, or a value that must be unique is already in use.", "Resolve the conflict, then retry the request."),
			ownError("413", "request_too_large", "Request exceeds the maximum allowed number of bytes.", ""),
			ownError("429", "rate_limit_error", "Your organization has hit a rate limit, reached its usage tier’s monthly spend cap, or reached a spend limit on the Claude Code workspace.", ""),
			ownError("500", "api_error", "An unexpected error has occurred internal to Anthropic’s systems.", "If the error persists, contact support with the request ID."),
			ownError("504", "timeout_error", "The request timed out while processing.", "For long-running Messages API requests, use the streaming Messages API."),
			ownError("529", "overloaded_error", "The API is temporarily overloaded.", ""),
		},
	},
	"openai": {
		Source: "https://developers.openai.com/api/docs/guides/error-codes", Page: "Error codes", Read: "23 December 2026",
		Codes: []ErrorCode{
			ownError("400", "Bad request", "", "Identify the cause before deciding whether to send another request."),
			ownError("400", "Invalid service_tier argument", "The requested or resolved service tier is not allowed for the project.", "Set service_tier to a tier allowed for the project, or update the allowed service tiers in project settings."),
			ownError("401", "Invalid Authentication", "Invalid Authentication", "Ensure the correct API key and requesting organization are being used."),
			ownError("401", "Incorrect API key provided", "The requesting API key is not correct.", "Ensure the API key used is correct, clear your browser cache, or generate a new one."),
			ownError("401", "You must be a member of an organization to use the API", "Your account is not part of an organization.", "Contact [OpenAI] to get added to a new organization or ask your organization manager to invite you to an organization."),
			ownError("401", "IP not authorized", "Your request IP does not match the configured IP allowlist for your project or organization.", "Send the request from the correct IP, or update your IP allowlist settings."),
			ownError("403", "Country, region, or territory not supported", "You are accessing the API from an unsupported country, region, or territory.", ""),
			ownError("404", "Not found", "The requested resource was not found for this request.", "Check the requested resource ID."),
			ownError("429", "credit_balance_exhausted", "The balance for this request is depleted.", "Confirm who pays and which balance the request uses."),
			ownError("429", "Rate limit reached for requests", "You are sending requests too quickly.", "Pace your requests and follow the Retry-After header when it’s present."),
			ownError("429", "slow_down", "Your request rate increased too quickly.", "Follow the Retry-After header when it’s present, reduce your request rate, and increase it gradually."),
			ownError("429", "organization_spend_limit_exceeded", "The request’s API organization reached its monthly hard spend limit.", "Ask its owner to verify the organization ID in the dashboard before reviewing the spend limit."),
			ownError("429", "project_spend_limit_exceeded", "Your project reached its enforced spend limit.", "Increase or remove the spend limit in your project settings."),
			ownError("429", "api_key_spend_limit_exceeded", "Your project API key reached its monthly hard spend limit.", "Increase or remove the key’s limit in API key settings, or wait for the monthly reset."),
			ownError("429", "organization_usage_limit_exceeded", "Your organization reached its OpenAI-assigned usage limit.", "Request a higher approved usage limit or contact support."),
			ownError("500", "The server had an error while processing your request", "Issue on [OpenAI’s] servers.", "Retry your request after a brief wait and contact [OpenAI] if the issue persists. Check the status page."),
			ownError("503", "server_is_overloaded", "The model is temporarily overloaded.", "Stop retrying on x-should-retry: false or at the deadline or attempt limit. After the full delay, retry only requests safe to repeat."),
		},
	},
	"gemini-api": {
		Source: "https://aistudio.google.com/docs/api-errors", Page: "API errors", Read: "23 December 2026",
		Note: "That page gives these as the codes of Google’s Interactions API.",
		Codes: []ErrorCode{
			ownError("400", "invalid_request", "The request payload is malformed or contains invalid parameters.", "Check your request syntax and parameters against the API reference."),
			ownError("400", "failed_precondition", "The request cannot be processed because a prerequisite is not met (for example, disabled billing).", "Verify project billing status or account prerequisites."),
			ownError("400", "parameter_unknown", "The request contains an unknown parameter.", "Remove the unrecognized parameter and retry."),
			ownError("401", "authentication", "The API key is missing, invalid, or expired.", "Verify your API key."),
			ownError("402", "payment_required", "Your Prepay credit balance is depleted.", "Add credits to your billing account, or turn on auto-reload. Don’t retry: the request won’t succeed until credits are added."),
			ownError("403", "permission_denied", "Your API key lacks permission for this resource, or your project is restricted or requires verification or billing changes.", "Check your API key permissions, verification status, and billing status."),
			ownError("404", "not_found", "The requested resource was not found.", "Verify the resource path and parameters."),
			ownError("404", "model_not_found", "The specified model was not found.", "Verify the model name or fall back to a different model."),
			ownError("409", "already_exists", "The entity you attempted to create already exists.", "Check if the resource already exists before re-creating."),
			ownError("409", "aborted", "The operation was aborted due to a conflict, concurrency check failure, or Live API session termination (such as the 120-second client inactivity timeout).", "For REST calls, retry at a higher application level."),
			ownError("416", "out_of_range", "Request parameter is outside the valid range.", "Check parameter values and limits."),
			ownError("429", "rate_limit_exceeded", "You have exceeded the per-minute or per-second request or token limit.", "Wait and retry with exponential backoff."),
			ownError("429", "quota_exceeded", "You have exceeded your daily quota.", "Wait until the quota resets or request a quota increase."),
			ownError("429", "too_many_requests", "You have made too many requests in a short period of time.", "Wait and retry with exponential backoff."),
			ownError("499", "cancelled", "The client cancelled the request before it completed.", "No action needed. This usually means the client disconnected."),
			ownError("500", "api_error", "An unexpected error occurred on the server.", "Retry the request. If it persists, contact support."),
			ownError("501", "unimplemented", "The operation or feature is not implemented or supported.", "Check API capabilities or switch to a supported feature."),
			ownError("503", "service_unavailable", "The service is temporarily overloaded or down.", "Wait and retry with exponential backoff."),
			ownError("504", "deadline_exceeded", "The request didn’t finish within the deadline.", "Remove or increase client deadline setting to use the server default."),
		},
	},
	"openrouter": {
		Source: "https://openrouter.ai/docs/api_reference/errors-and-debugging", Page: "Errors and Debugging", Read: "23 December 2026",
		Note: "These are some of its typed error codes, the error_type values; its page lists more. An error that happens while a model is answering can arrive with HTTP 200, so check the body too.",
		Codes: []ErrorCode{
			ownError("400", "invalid_request", "A request parameter is malformed or missing.", ""),
			ownError("400", "invalid_prompt", "A specific message in the request (input on the Responses API, messages on Chat Completions) is invalid (e.g. unsupported role, empty content).", ""),
			ownError("400", "context_length_exceeded", "The combined input and output tokens exceed the model’s context window.", ""),
			ownError("401", "authentication", "The API key is missing, invalid, or revoked.", ""),
			ownError("402", "payment_required", "The account or API key has insufficient credits.", "Add credits and retry."),
			ownError("403", "permission_denied", "The key is valid but lacks the required permission or the request was blocked by a guardrail.", ""),
			ownError("403", "content_policy_violation", "The input or output was flagged by a content filter that runs separately from the model (provider- or OpenRouter-level), such as Gemini’s SAFETY block.", ""),
			ownError("404", "not_found", "The requested resource (model, file, etc.) does not exist.", ""),
			ownError("413", "payload_too_large", "The request body exceeds the maximum allowed size.", ""),
			ownError("429", "rate_limit_exceeded", "Request- or token-level rate limit hit.", "Respect the Retry-After header before retrying."),
			ownError("500", "server", "An unexpected internal error. The upstream error message is masked on this type.", ""),
			ownError("502", "provider_unavailable", "The upstream provider returned an invalid or empty response. OpenRouter may auto-retry with another provider if fallback routing is enabled.", ""),
			ownError("503", "provider_overloaded", "The upstream provider is temporarily overloaded.", "Retry after a short delay."),
			ownError("504", "timeout", "The provider did not respond within the allowed time.", ""),
		},
	},
	"bedrock": {
		Source: "https://docs.aws.amazon.com/bedrock/latest/userguide/troubleshooting-api-error-codes.html", Page: "Troubleshooting Amazon Bedrock API Error Codes", Read: "23 December 2026",
		Codes: []ErrorCode{
			ownError("400", "ValidationError", "The input fails to satisfy the constraints specified by Amazon Bedrock.", "Review the API documentation to ensure all required parameters are included and formatted correctly."),
			ownError("400", "IncompleteSignature", "The request signature does not conform to AWS standards.", "Make sure you are using an AWS SDK version that supports Amazon Bedrock."),
			ownError("400", "InvalidAction", "The action or operation requested is invalid", "We suggest double-checking the spelling and formatting of the action name in your request."),
			ownError("400", "NotAuthorized", "You do not have permission to perform this action.", "Review your IAM permissions and make sure you have the necessary rights to perform the requested action on Amazon Bedrock resources."),
			ownError("400", "RequestExpired", "The request is no longer valid due to expired timestamps.", "Make sure your system clock is correctly synchronized with a reliable time source."),
			ownError("403", "AccessDeniedException", "You do not have sufficient permissions to perform the requested action.", "Verify that your IAM user or role has the necessary permissions for the action you are attempting."),
			ownError("403", "InvalidClientTokenId", "The X.509 certificate or AWS access key ID provided does not exist in our records.", "Verify that you are using the correct AWS access key ID."),
			ownError("404", "ResourceNotFound", "The requested resource could not be found.", "Verify the correctness of model ID, endpoint name, or other resource identifiers in your request."),
			ownError("429", "ThrottlingException", "The request was denied due to exceeding the account quotas for Amazon Bedrock.", "Check the Amazon Bedrock service quotas in the Amazon Bedrock service quotas console to learn about the limits allotted to your account."),
			ownError("500", "InternalFailure", "The request processing has failed due to a server error", "We suggest employing AWS recommended approach of using retries with exponential backoff and random jitter for improved reliability."),
			ownError("503", "ServiceUnavailable", "The service is temporarily unable to handle the request.", "We suggest employing AWS recommended approach of using retries with exponential backoff and random jitter for improved reliability."),
			ownError("529", "overloaded_error", "The model is temporarily unable to process the request because of high demand or insufficient serving capacity.", "Retry the request using exponential backoff and random jitter."),
		},
	},
	"deepseek": {
		Source: "https://api-docs.deepseek.com/quick_start/error_codes/", Page: "Error Codes", Read: "25 December 2026",
		Codes: []ErrorCode{
			ownError("400", "Invalid Format", "Invalid request body format.", "Please modify your request body according to the hints in the error message."),
			ownError("401", "Authentication Fails", "Authentication fails due to the wrong API key.", "Please check your API key."),
			ownError("402", "Insufficient Balance", "You have run out of balance.", "Please check your account’s balance, and go to the Top up page to add funds."),
			ownError("408", "Request Timeout", "The file upload was too slow, for example in the OCR or speech to text API.", "Check your network and retry."),
			ownError("413", "Request Too Large", "The uploaded file is too large, for example in the OCR or speech to text API.", "Reduce the file size."),
			ownError("422", "Invalid Parameters", "Your request contains invalid parameters.", "Please modify your request parameters according to the hints in the error message."),
			ownError("429", "Rate Limit Reached", "You are sending requests too quickly, or have exceeded a concurrency or QPS limit.", "Please pace your requests reasonably."),
			ownError("500", "Server Error", "[DeepSeek’s] server encounters an issue.", "Please retry your request after a brief wait and contact [DeepSeek] if the issue persists."),
			ownError("503", "Server Overloaded", "The server is overloaded due to high traffic.", "Please retry your request after a brief wait."),
			ownError("504", "Gateway Timeout", "The request did not finish within its time limit, for example in the OCR API or a document upload.", "Retry later, or send a smaller file."),
		},
	},
	"azure-openai": {
		Source: "https://learn.microsoft.com/en-us/azure/foundry/openai/how-to/quota", Page: "Manage Azure OpenAI in Microsoft Foundry Models quota", Read: "25 December 2026",
		Note:  "It is about the 429 error alone.",
		Title: "429: three causes", Rest: true,
		Codes: []ErrorCode{
			ownError("429", "Rate limit exceeded", "Your requests exceeded the TPM or RPM rate limit for your deployment’s allocated quota.", "Increase the deployment’s TPM allocation, rebalance quota across deployments, or request a quota increase."),
			ownError("429", "System capacity throttling", "Backend capacity is constrained. This condition is often transient.", "Retry after the retry-after-ms delay. If persistent, consider upgrading to Provisioned Throughput (PTU) for guaranteed capacity."),
			ownError("429", "Temporary rate limit adjustment", "Standard (pay-as-you-go) deployments share a resource pool. When demand approaches capacity limits, the system temporarily reduces your deployment’s effective rate limit to maintain reliability for all customers. This reduction is protective and temporary.", "Retry with retry-after-ms backoff. The adjustment typically resolves within a few hours. For workloads requiring consistent throughput, consider Provisioned Throughput (PTU)."),
		},
	},
	// Claude Code shows its errors as messages, and most carry no code.
	"claude-code": {
		Source: "https://code.claude.com/docs/en/errors", Page: "Error reference", Read: "25 December 2026",
		Note:  "These are some of its messages; that page lists more. It says that Claude Code “retries transient failures up to 10 times with exponential backoff” before it shows an error.",
		Title: "errors: what each message means", Messages: true,
		Codes: []ErrorCode{
			ownError("529", "Repeated 529 Overloaded errors", "The API is temporarily at capacity across all users. […] A 529 is not your usage limit and doesn’t count against your quota.", "Try again in a few minutes […] Run /model and switch to a different model to keep working, since capacity is tracked per model."),
			ownError("500", "500 Internal server error", "A 5xx from the API itself indicates an unexpected failure inside the API. It is not caused by your prompt, settings, or account.", "Wait a minute, then send your message again."),
			ownError("429", "Request rejected (429)", "Your API provider, gateway, or proxy is limiting requests.", "Run /status and confirm the active credential is the one you expect. A stray ANTHROPIC_API_KEY in your environment can route requests through a low-tier key instead of your subscription."),
			ownError("", "Server is temporarily limiting requests", "The API applied a short-lived throttle that is unrelated to your plan quota.", "Wait briefly and try again"),
			ownError("", "You’ve hit your session limit", "Claude Code blocks further requests until the reset time shown in the message. The session and weekly limits are shared across all models, so switching models doesn’t restore access.", "Wait for the reset time shown in the error"),
			ownError("", "You’ve hit your weekly limit", "Usage counts against the session and weekly allowances at the same time. A single burst of heavy activity, such as a large workflow fanout, can exhaust the weekly allowance before the session window resets.", "Wait for the reset time shown in the error"),
			ownError("", "You’ve hit your Opus limit", "The Opus and Sonnet limits each apply only to requests to that model family, so switching to a model outside the family with /model keeps you working.", ""),
			ownError("", "Credit balance is too low", "Your Console organization has run out of prepaid credits, or Claude Code is sending your requests with a Console API key when you meant to use your subscription.", "If you have a Pro, Max, Ultra, Team, or Enterprise plan and see this, run /status and check the API key row."),
			ownError("", "Unable to connect to API", "The TCP connection to the API failed or never completed.", "Confirm you can reach the API host from the same shell by running curl -I https://api.anthropic.com."),
			ownError("", "Request timed out", "The API didn’t respond before the connection deadline.", "Retry the request"),
			ownError("", "Connection lost mid-response", "[The] connection dropped. You also see this variant when a proxy or gateway ends the response body cleanly before the response has finished.", "In an interactive session, reply with continue."),
		},
	},
}
