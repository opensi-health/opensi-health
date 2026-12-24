package web

// The error names a provider gives in its own documentation. Each meaning and
// suggestion is quoted from the page named as its source, read on the date
// given; nothing here is from memory. Do is empty where no
// suggestion is quoted here, which does not say that the page has none. Only a provider with a table here has an errors page that says
// something of its own, and only those are in the sitemap.

// providerErrors is one provider's error table and where it was read.
type providerErrors struct {
	Source, Page, Read string
	// Note is what a reader has to know about the table as a whole.
	Note  string
	Codes []ErrorCode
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
			ownError("400", "invalid_request_error", "There’s an issue with the format or content of your request. The API might also use this error type for other 4XX status codes not listed in this section.", "If the message names a problem with your request, look for it in Common validation errors."),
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
			ownError("401", "You must be a member of an organization to use the API", "Your account is not part of an organization.", "Contact us to get added to a new organization or ask your organization manager to invite you to an organization."),
			ownError("401", "IP not authorized", "Your request IP does not match the configured IP allowlist for your project or organization.", "Send the request from the correct IP, or update your IP allowlist settings."),
			ownError("403", "Country, region, or territory not supported", "You are accessing the API from an unsupported country, region, or territory.", "Please see this page for more information."),
			ownError("404", "Not found", "The requested resource was not found for this request.", "Check the requested resource ID. If error.code is model_not_found, follow the model availability checks."),
			ownError("429", "credit_balance_exhausted", "The balance for this request is depleted.", "Confirm who pays and which balance the request uses."),
			ownError("429", "Rate limit reached for requests", "You are sending requests too quickly.", "Pace your requests and follow the Retry-After header when it’s present. Read the Rate limit guide."),
			ownError("429", "slow_down", "Your request rate increased too quickly.", "Follow the Retry-After header when it’s present, reduce your request rate, and increase it gradually."),
			ownError("429", "organization_spend_limit_exceeded", "The request’s API organization reached its monthly hard spend limit.", "Ask its owner to verify the organization ID in the dashboard before reviewing the spend limit."),
			ownError("429", "project_spend_limit_exceeded", "Your project reached its enforced spend limit.", "Increase or remove the spend limit in your project settings."),
			ownError("429", "api_key_spend_limit_exceeded", "Your project API key reached its monthly hard spend limit.", "Increase or remove the key’s limit in API key settings, or wait for the monthly reset."),
			ownError("429", "organization_usage_limit_exceeded", "Your organization reached its OpenAI-assigned usage limit.", "Request a higher approved usage limit or contact support."),
			ownError("500", "The server had an error while processing your request", "Issue on our servers.", "Retry your request after a brief wait and contact us if the issue persists. Check the status page."),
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
			ownError("402", "payment_required", "Your Prepay credit balance is depleted.", "Add credits to your billing account, or turn on auto-reload. Don't retry: the request won't succeed until credits are added."),
			ownError("403", "permission_denied", "Your API key lacks permission for this resource, or your project is restricted or requires verification or billing changes.", "Check your API key permissions, verification status, and billing status. See Project restricted or unavailable."),
			ownError("404", "not_found", "The requested resource was not found.", "Verify the resource path and parameters."),
			ownError("404", "model_not_found", "The specified model was not found.", "Verify the model name or fall back to a different model."),
			ownError("409", "already_exists", "The entity you attempted to create already exists.", "Check if the resource already exists before re-creating."),
			ownError("409", "aborted", "The operation was aborted due to a conflict, concurrency check failure, or Live API session termination (such as the 120-second client inactivity timeout).", "For REST calls, retry at a higher application level. For Live API sessions, see Live API WebSocket close codes."),
			ownError("416", "out_of_range", "Request parameter is outside the valid range.", "Check parameter values and limits."),
			ownError("429", "rate_limit_exceeded", "You have exceeded the per-minute or per-second request or token limit.", "Wait and retry with exponential backoff."),
			ownError("429", "quota_exceeded", "You have exceeded your daily quota.", "Wait until the quota resets or request a quota increase."),
			ownError("429", "too_many_requests", "You have made too many requests in a short period of time.", "Wait and retry with exponential backoff."),
			ownError("499", "cancelled", "The client cancelled the request before it completed.", "No action needed. This usually means the client disconnected."),
			ownError("500", "api_error", "An unexpected error occurred on the server.", "Retry the request. If it persists, contact support."),
			ownError("501", "unimplemented", "The operation or feature is not implemented or supported.", "Check API capabilities or switch to a supported feature."),
			ownError("503", "service_unavailable", "The service is temporarily overloaded or down.", "Wait and retry with exponential backoff."),
			ownError("504", "deadline_exceeded", "The request didn't finish within the deadline.", "Remove or increase client deadline setting to use the server default."),
		},
	},
	"openrouter": {
		Source: "https://openrouter.ai/docs/api_reference/errors-and-debugging", Page: "Errors and Debugging", Read: "23 December 2026",
		Note: "These are some of its typed error codes, the error_type values; its page lists more. An error that happens while a model is answering can arrive with HTTP 200, so check the body too.",
		Codes: []ErrorCode{
			ownError("400", "invalid_request", "A request parameter is malformed or missing.", ""),
			ownError("400", "invalid_prompt", "A specific message in the request (input on the Responses API, messages on Chat Completions) is invalid (e.g. unsupported role, empty content).", ""),
			ownError("400", "context_length_exceeded", "The combined input and output tokens exceed the model's context window.", ""),
			ownError("401", "authentication", "The API key is missing, invalid, or revoked.", ""),
			ownError("402", "payment_required", "The account or API key has insufficient credits.", "Add credits and retry."),
			ownError("403", "permission_denied", "The key is valid but lacks the required permission or the request was blocked by a guardrail.", ""),
			ownError("403", "content_policy_violation", "The input or output was flagged by a content filter that runs separately from the model (provider- or OpenRouter-level), such as Gemini's SAFETY block.", ""),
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
}
