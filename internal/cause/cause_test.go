package cause

import (
	"strings"
	"testing"
)

// The names and the sentences of the reference rule.
var names = []Name{
	{"azure-openai", "Azure OpenAI"},
	{"aws", "AWS"},
	{"aws", "Amazon Web Services"},
	{"aws", "Amazon CloudFront"},
	{"aws", "AWS CloudFront"},
	{"azure", "Azure"},
	{"azure", "Microsoft Azure"},
	{"google-cloud", "Google Cloud"},
	{"google-cloud", "Google Cloud Platform"},
	{"google-cloud", "GCP"},
	{"cloudflare", "Cloudflare"},
	{"github", "GitHub"},
	{"vercel", "Vercel"},
	{"supabase", "Supabase"},
	{"openai", "OpenAI"},
	{"anthropic", "Anthropic"},
	{"microsoft-365", "Microsoft 365"},
	{"xai", "xAI"},
	{"xai", "SpaceXAI"},
	{"openrouter", "OpenRouter"},
	{"bedrock", "Amazon Bedrock"},
	{"bedrock", "AWS Bedrock"},
}

var yes = []struct{ text, slug string }{
	{"Root cause confirmed to global Amazon Web Services outage.", "aws"},
	{"Hugging Face platform is unavailable from most regions in the world due following a global outage from Amazon Web Services.", "aws"},
	{"mail, calendar and search tools in the Microsoft 365 connector and Claude for Outlook returned errors for many requests because of a Microsoft 365 service incident.", "microsoft-365"},
	{"This issue is caused by a Microsoft 365 service incident, and mail, calendar and search tools in the Microsoft 365 connector are still failing", "microsoft-365"},
	{"We are continuing to monitor an issue with our services that is impacting customer experiences due to an ongoing global cloudflare outage .", "cloudflare"},
	{"Our team is has identified that is due to a global cloudflare outage and is working", "cloudflare"},
	{"caused by an ongoing GitHub incident affecting Git operations.", "github"},
	{"This is due to an unexpected outage in our provider Supabase.", "supabase"},
	{"We're currently experiencing intermittent issues due to an ongoing AWS service disruption.", "aws"},
	{"API services unavailable as a downstream effect of the large AWS outage", "aws"},
	{"This is due to an ongoing outage with Cloudflare.", "cloudflare"},
	{"This is due to an ongoing AWS outage and we do not have an ETA.", "aws"},
}

// mention: sentences that name a provider and may or may not name a cause.
var mention = []struct{ text, slug string }{
	{"There is an ongoing outage with cloudflare that are degrading or blocking Runpod products.", ""},
	{"AWS us-east-1 is experiencing an outage and many of our services are affected.", ""},
	{"The AWS outage today has had a partial impact on Gamma.", ""},
	{"We have identified an impact to batch processing related to the current Google Cloud outage.", ""},
	{"due to the outage with Cloudflare services, some API requests were impacted", "cloudflare"},
}

// no: sentences that deny, hedge or only mention a provider.
var no = []string{
	"We have identified an issue with an upstream provider affecting the Microsoft 365 connector.",
	"The errors stemmed from a faulty configuration rollout by an upstream third-party networking provider.",
	"Our routing system incorrectly interpreted a configuration update and stopped directing requests.",
	"This was not caused by the AWS outage.",
	"We believe this may be due to an AWS issue.",
	"Errors caused by our migration to AWS.",
	"We moved traffic to Azure because of an incident in our own cluster.",
	"We are still investigating the root cause and are in contact with AWS about the incident.",
	"The root cause is a bad deploy on our side; AWS reports no issues.",
	"Because of an incident in our own cluster, we moved traffic to Azure.",
	"Errors were caused by an issue during our migration to AWS.",
	"Requests are failing due to an issue in our Microsoft 365 connector.",
	"Queries are slow due to a storage failure on our us-east-1 cluster.",
	"Project creation is failing due to an issue with our control plane in AWS us-east-1.",
	"Sign-in fails because of an issue with our GitHub integration.",
	"Webhooks are delayed because of a problem in our Cloudflare configuration.",
	"Elevated errors are due to a surge in traffic following an OpenAI outage.",
	"Errors are due to an issue parsing requests from OpenAI SDK clients.",
	"Latency rose as a result of our own failover test, run ahead of any AWS outage.",
	"We have postponed maintenance because of the AWS outage; our services are healthy.",
	"Errors were caused by our bug, first mistaken for an Azure problem.",
	"Monitoring the AWS outage: no impact on our services",
	"Not affected by the Cloudflare outage",
	"Investigating reports linked to possible Azure outage",
	"We are no longer seeing errors from the AWS outage.",
	"Requests fail because of an outage in our Azure cluster.",
	"We saw more traffic because of the OpenAI outage.",
	"Capacity is tight because of the Anthropic outage as users moved to us.",
	"Errors are due to a failure in our GitHub Actions pipeline.",
	"Errors are due to a failure in GitHub Actions workflow we maintain.",
	"Sign-ups are paused due to the AWS incident last month.",
	"The root cause was AWS outage handling code that we shipped on Monday.",
	"The outage at our data centre was due to a failure in cooling, not AWS.",
	"Requests to Claude models fail because of Anthropic rate limits.",
	"Unlike the errors caused by the AWS outage in October, this one is ours.",
}

func TestASentenceThatNamesACause(t *testing.T) {
	m := New(names)

	for _, c := range yes {
		got := m.Find(c.text, "")
		if got.Slug != c.slug || got.Sentence == "" {
			t.Errorf("Find(%q) = %q, want %q", c.text, got.Slug, c.slug)
		}
	}

	for _, c := range mention {
		if got := m.Find(c.text, ""); got.Slug != c.slug {
			t.Errorf("Find(%q) = %q, want %q", c.text, got.Slug, c.slug)
		}
	}

	if got := m.Find("Errors are due to an Azure OpenAI incident.", ""); got.Slug != "azure-openai" {
		t.Errorf("the longest name wins: got %q", got.Slug)
	}

	// "with the" is not one of the reference's ways to say "our provider":
	// it names nobody, and above all not Azure or OpenAI.
	if got := m.Find("Errors are due to an incident with the Azure OpenAI service.", ""); got.Slug != "" {
		t.Errorf("got %q", got.Slug)
	}
}

func TestI72ASentenceThatDeniesHedgesOrOnlyMentionsAProviderNamesNobody(t *testing.T) {
	m := New(names)

	for _, text := range no {
		if got := m.Find(text, ""); got.Slug != "" {
			t.Errorf("Find(%q) = %q, want nobody", text, got.Slug)
		}
	}

	if len(yes)+len(no) != 47 {
		t.Errorf("%d sentences", len(yes)+len(no))
	}
}

// A question, a condition, a plan or a guess taken back names nobody. What the
// vendor plainly says still counts.
func TestI72AnUnsettledSentenceNamesNobody(t *testing.T) {
	m := New(names)

	for _, text := range []string{
		"Is this due to an AWS outage?",
		"We are checking whether errors are due to an AWS outage.",
		"We are investigating errors, initially attributed due to an AWS outage, that we now know came from our own deploy.",
		"Failover would be triggered due to an AWS outage.",
		"In the event of errors due to an AWS outage, traffic fails over.",
		"In case of errors due to an AWS outage, traffic fails over.",
		"This will happen again only due to an AWS outage.",
		"Requests should fail only due to an AWS outage.",
		"It is unclear if errors are due to an AWS outage.",
		"Errors are due to an AWS outage, we first thought.",
		"Requests to Claude are failing due to an outage at Anthropic and an outage at AWS.",
		"Requests are failing due to an outage at AWS, Cloudflare and GitHub.",
		"Requests are failing due to an AWS outage and a Cloudflare outage.",
		"Errors are due to an AWS outage or a Cloudflare outage.",
		"Errors are due to an AWS outage, we suspect.",
		"Errors are due to an AWS outage, we believe.",
		"Errors are possibly due to an AWS outage.",
		"Errors are due to an AWS outage, possibly.",
		"Errors are due to an AWS outage, most likely.",
		"Errors are due to an AWS outage, although this is not confirmed.",
		"Errors are due to an AWS outage (not yet confirmed).",
		"Errors are due to an AWS outage. This has not yet been confirmed.",
		"Errors are due to an AWS outage. We haven’t confirmed it.",
		"We initially thought this was due to an AWS outage.",
		"Customers report that this is due to an AWS outage.",
		"We are verifying that the errors are due to an AWS outage.",
		"We are working to confirm the errors are due to an AWS outage.",
		"Should errors occur due to an AWS outage, retry.",
		"Errors due to an AWS outage would be shown here.",
		"Neither errors nor delays are due to an AWS outage.",
		"We doubt this is due to an AWS outage.",
	} {
		if got := m.Find(text, ""); got.Slug != "" {
			t.Errorf("Find(%q) = %q, want nobody", text, got.Slug)
		}
	}

	for text, slug := range map[string]string{
		"Requests are failing due to an AWS outage.":                                            "aws",
		"Root cause was a Cloudflare outage.":                                                   "cloudflare",
		"Errors are due to an outage at our upstream provider, Cloudflare.":                     "cloudflare",
		"Requests are failing again due to an AWS outage.":                                      "aws",
		"We will continue to monitor as requests fail due to an AWS outage.":                    "aws",
		"Users will see errors due to an AWS outage.":                                           "aws",
		"Due to an ongoing Cloudflare outage, some requests are failing.":                       "cloudflare",
		"Health checks are failing due to an AWS outage and we will post an update in an hour.": "aws",
		"Requests are failing due to an outage at Anthropic and we are routing to AWS.":         "anthropic",
		"Errors are due to an AWS outage. We are waiting for AWS to recover.":                   "aws",
		"What happened? Errors are due to an AWS outage.":                                       "aws",
		"Errors are due to an AWS outage and we are waiting for AWS to recover.":                "aws",
		"Due to an ongoing AWS outage, requests to OpenAI models fail.":                         "aws",
	} {
		if got := m.Find(text, ""); got.Slug != slug {
			t.Errorf("Find(%q) = %q, want %q", text, got.Slug, slug)
		}
	}

	if m.Denies("We initially saw errors, not caused by AWS.", "aws") == "" {
		t.Error("a denial that says initially is lost")
	}
}

func TestTwoProvidersOrTheServiceItselfNameNobody(t *testing.T) {
	m := New(names)

	if got := m.Find("Errors are due to an AWS outage. They are also due to a Cloudflare outage.", ""); got.Slug != "" {
		t.Errorf("two providers: got %q", got.Slug)
	}

	if got := m.Find("Errors are due to an AWS outage.", "aws"); got.Slug != "" {
		t.Errorf("a provider's own words about itself: got %q", got.Slug)
	}
}

func TestOnlyAnOutrightDenialDenies(t *testing.T) {
	m := New(names)

	for _, text := range []string{
		"This was not caused by the AWS outage.",
		"The errors are unrelated to AWS.",
		"We have ruled out AWS.",
		"We have ruled out an issue with our provider AWS.",
		"An AWS outage has been ruled out.",
		"This was not due to an Amazon Web Services incident.",
	} {
		if s := m.Denies(text, "aws"); s == "" {
			t.Errorf("Denies(%q) found nothing", text)
		}
	}

	for _, text := range []string{
		"AWS has not yet recovered.",
		"We have not ruled out AWS.",
		"This may not be caused by AWS.",
		"This was not caused by our deploy. AWS is down.",
		"This was not caused by the Cloudflare outage.",
		"Errors are due to an AWS outage.",
	} {
		if s := m.Denies(text, "aws"); s != "" {
			t.Errorf("Denies(%q) = %q, want nothing", text, s)
		}
	}
}

func TestAMentionIsTheSentenceThatNamesTheProvider(t *testing.T) {
	m := New(names)

	got := m.Mentions("We see errors. The AWS outage today has had a partial impact on Gamma. More soon.", "")
	if len(got) != 1 || got[0].Slug != "aws" || got[0].Sentence != "The AWS outage today has had a partial impact on Gamma." {
		t.Errorf("mentions = %+v", got)
	}

	if got := m.Mentions("Errors on Azure OpenAI.", ""); len(got) != 1 || got[0].Slug != "azure-openai" {
		t.Errorf("a longer name is one provider: %+v", got)
	}

	if got := m.Mentions("Lawsuits and jaws are not AWSome.", ""); len(got) != 0 {
		t.Errorf("a name inside a word: %+v", got)
	}

	long := strings.Repeat("word ", 80) + "about AWS."
	if got := Cut(long); len([]rune(got)) > MaxSentence || !strings.HasSuffix(got, "…") || strings.HasSuffix(got, " …") {
		t.Errorf("cut = %q", got)
	}
}

func TestANameInSmallLettersIsNoMention(t *testing.T) {
	m := New([]Name{{"replicate", "Replicate"}})

	if got := m.Mentions("We could not replicate the problem.", ""); len(got) != 0 {
		t.Errorf("an everyday word is a mention: %v", got)
	}

	if got := m.Mentions("Models on Replicate fail.", ""); len(got) != 1 {
		t.Errorf("the name is a mention: %v", got)
	}
}

// A correction takes the cause back only when it is about the cause.
func TestOnlyACorrectionOfTheCauseTakesItBack(t *testing.T) {
	m := New(names)

	const blamed = "Errors are due to an AWS outage. "

	for text, back := range map[string]bool{
		"Our earlier update was incorrect.":                                                      true,
		"Sorry, that was wrong.":                                                                 true,
		"Correction: this was caused by our own deploy.":                                         true,
		"Correction: the outage that started at 14:05 UTC was not caused by AWS.":                true,
		"Our previous update wrongly blamed an upstream provider.":                               true,
		"We no longer believe a provider caused this.":                                           true,
		"The cause turned out to be our own deploy.":                                             true,
		"We have identified the root cause: a faulty configuration change on our side.":          true,
		"The errors were caused by a change we deployed.":                                        true,
		"The outage was caused by a faulty change on our side.":                                  true,
		"This was caused by a configuration change on our side.":                                 true,
		"The errors were due to a misconfiguration on our end.":                                  true,
		"The issue was caused by a bad deploy on our side.":                                      true,
		"The root cause has been identified as a faulty change on our side.":                     true,
		"Our earlier update at 14:05 UTC was incorrect.":                                         true,
		"The earlier update about AWS was wrong.":                                                true,
		"We have identified a faulty change on our side as the root cause.":                      true,
		"We incorrectly attributed this to AWS.":                                                 true,
		"Correction: this is not AWS.":                                                           true,
		"We were wrong.":                                                                         true,
		"Errors have dropped because of a change we made.":                                       false,
		"Error rates have recovered due to a change we deployed.":                                false,
		"Correction: the affected region is us-east-1, not US-West-2.":                           false,
		"Correction: times are in UTC, not PST.":                                                 false,
		"Correction: Europe is also impacted.":                                                   false,
		"Our previous update incorrectly stated that the issue was resolved.":                    false,
		"Our earlier update had an incorrect ETA.":                                               false,
		"We have confirmed that the cause is AWS and we moved traffic to our own servers.":       false,
		"The earlier update about the start time was wrong.":                                     false,
		"Errors are still due to the AWS outage affecting systems on our side.":                  false,
		"We apologize, our previous update was incorrect.":                                       true,
		"Our earlier update was incorrect, and we apologize for the confusion.":                  true,
		"Our earlier update was incorrect and we are investigating further.":                     true,
		"Our earlier update was incorrect and we will post again at 15:00 UTC.":                  true,
		"Our earlier update was incorrect and customers may continue to see errors.":             true,
		"The previous update was sent in error.":                                                 true,
		"Our initial assessment was incorrect, the problem is in our API gateway.":               true,
		"Correction: this was an internal configuration error.":                                  true,
		"We were mistaken, this is an internal issue.":                                           true,
		"Please disregard our previous update, it was incorrect.":                                true,
		"The outage was caused by an expired certificate on our side.":                           true,
		"The incident has been resolved and was due to a bad deploy on our side.":                true,
		"Our earlier update was incorrect and has been removed from the affected incident.":      true,
		"The update posted at 14:05 UTC was incorrect.":                                          true,
		"The root cause was a bug introduced in our latest release.":                             true,
		"Normal traffic failed because of a faulty change on our side.":                          true,
		"Errors are occurring again due to a bad change on our side.":                            true,
		"We are seeing fewer errors because of a configuration change on our side.":              false,
		"The previous report of full recovery was wrong.":                                        false,
		"Traffic is flowing again due to a configuration change we made on our side.":            false,
		"Requests are succeeding again because of a change we deployed.":                         false,
		"Service is stable as a result of a change we deployed.":                                 false,
		"The queue was cleared as a result of a change we made.":                                 false,
		"Correction: this affects ChatGPT, not Codex.":                                           false,
		"Correction: the API is down, not the Console.":                                          false,
		"Correction: the outage began earlier than stated because of a delay in our monitoring.": false,
		"We have confirmed that errors are caused by AWS and our own systems are healthy.":       false,
		"Our earlier update was wrong: the affected products are Chat and API.":                  false,
		"We have posted an update.":                                                              false,
		"Our previous report of an AWS outage was incorrect.":                                    true,
		"Our earlier statement that AWS was at fault was wrong.":                                 true,
		"Our earlier update naming AWS was incorrect.":                                           true,
		"Our initial assessment that this was an AWS issue was incorrect.":                       true,
		"Our earlier update was wrong: AWS is fully operational.":                                true,
		"Our earlier update was incorrect and service has since been restored.":                  true,
		"Our previous update was incorrect, and the affected services are recovering.":           true,
		"We need to correct our earlier update: it was wrong.":                                   true,
		"The root cause turned out to be a bug in our own code.":                                 true,
		"We made a mistake in our previous update: the outage was ours.":                         true,
		"The root cause was an internal networking issue.":                                       false,
		"We identified the cause as an internal misconfiguration.":                               false,
		"This was not an AWS issue.":                                                             true,
		"The outage was caused by a change on our side, not AWS.":                                true,
		"Our earlier update incorrectly named AWS.":                                              true,
		"Our previous update incorrectly said the API was unaffected.":                           false,
		"Our previous update incorrectly said that Claude was down.":                             false,
		"Our earlier update wrongly said the fix was live.":                                      false,
		"Our earlier update incorrectly said that AWS had recovered.":                            false,
		"The status of the API in our previous update was wrong.":                                false,
		"Our initial report was incorrect about the number of customers affected.":               false,
		"Our previous update had a wrong count of failed requests.":                              false,
		"Our previous update was posted in the wrong channel.":                                   false,
		"Our previous update was sent to the wrong customers.":                                   false,
		"We have failed over because of errors on our side of the AWS connection.":               false,
		"Some jobs failed due to timeouts on our side while AWS was down.":                       false,
		"Latency is elevated due to a change we made to fail over to another region.":            false,
		"Our earlier update gave an incorrect cause code for the affected region.":               false,
		"Success rates are up because of a change we made.":                                      false,
		"API calls work again due to a change we released.":                                      false,
		"Correction: Codex is affected, not ChatGPT.":                                            false,
		"This is wrong for customers in the EU, who are not affected.":                           false,
		"Correction: the first errors were at 2 PM Eastern, not Pacific.":                        false,
		"Correction: customers in Asia are impacted because AWS is down in Singapore.":           false,
		"Our investigation determined that the outage was not a service provider issue from AWS, and instead stemmed from an internal automated process.": true,
		"This issue was caused by our own change and not related to any third-party software and services.":                                               true,
		"The outage was not caused by a third-party provider, it was due to a bug on our side.":                                                           true,
		"Cloudflare confirmed that the disruption was caused by an internal change in their firewall.":                                                    false,
		"The issue was not caused, directly or indirectly, by a cyber attack.":                                                                            false,
		"The outage was not caused by our provider's DNS.":                                                                                                false,
		"This incident was resolved at 22:13, but the update was not reflected on the status page at the time.":                                           false,
		"Correction: AWS is not experiencing an outage; the errors came from our own deploy.":                                                             true,
		"There was no AWS outage; the errors were caused by our own network change.":                                                                      true,
		"AWS was operating normally; the errors were caused by our own deploy.":                                                                           true,
		"The AWS status is healthy and the errors were due to a configuration change on our side.":                                                        true,
		"The errors were caused by our own deploy rather than by AWS.":                                                                                    true,
		"The errors were caused by a bug on our side, and AWS was healthy throughout.":                                                                    true,
		"Correction: the errors were caused by a faulty deploy, not by AWS.":                                                                              true,
		"The information in our previous update was incorrect.":                                                                                           true,
		"The information shared in our previous update was wrong.":                                                                                        true,
		"The details in our last update were incorrect.":                                                                                                  true,
		"What we said in our previous update was incorrect.":                                                                                              true,
		"The root cause given in our last update was incorrect.":                                                                                          true,
		"After further investigation, we have determined that AWS was not at fault.":                                                                      true,
		"Upon further investigation, the root cause was a misconfiguration in our own load balancer.":                                                     true,
		"The issue was not with AWS but with our internal DNS configuration.":                                                                             true,
		"Further investigation showed that the issue originated in our own infrastructure.":                                                               true,
		"We apologize for the confusion: AWS was not involved in this incident.":                                                                          true,
		"AWS has confirmed that there is no outage on their side; the cause was a bug in our latest release.":                                             true,
		"This turned out to be an issue on our side.":                                                                                                     true,
		"It turned out to be a problem with our own configuration.":                                                                                       true,
		"Contrary to our earlier update, the errors were caused by our own deploy.":                                                                       true,
		"We initially believed AWS was the cause, but have since traced the errors to our own deploy.":                                                    true,
		"We initially attributed this to AWS, but the root cause was a bad deploy on our side.":                                                           true,
		"Our engineers traced the errors to a memory leak in our own code.":                                                                               true,
		"The errors were caused by a configuration change on our side and not by AWS.":                                                                    true,
		"The information we posted earlier was incorrect.":                                                                                                true,
		"Our previous update contained incorrect information.":                                                                                            true,
		"Our previous update was not accurate.":                                                                                                           true,
		"The previous update was sent by mistake.":                                                                                                        true,
		"The root cause was incorrectly identified as AWS.":                                                                                               true,
		"The incident was wrongly attributed to AWS.":                                                                                                     true,
		"This was our fault, not AWS's.":                                                                                                                  true,
		"The AWS attribution in our last update was a mistake.":                                                                                           true,
		"Our previous update was not correct.":                                                                                                            true,
		"The cause was wrongly reported as an AWS outage.":                                                                                                true,
		"We mistakenly reported an AWS outage as the cause.":                                                                                              true,
		"Our initial diagnosis was wrong.":                                                                                                                true,
		"Root cause: internal deployment error.":                                                                                                          false,
		"Our earlier update was wrong: AWS has not recovered yet.":                                                                                        false,
		"Our last update incorrectly said the AWS outage had ended.":                                                                                      false,
		"Our last update incorrectly said the AWS outage began at 14:00 UTC.":                                                                             false,
		"Our last update incorrectly said AWS expected a fix by 14:00 UTC.":                                                                               false,
		"Our last update gave the wrong AWS region.":                                                                                                      false,
		"Our last update listed the wrong AWS services.":                                                                                                  false,
		"Our previous update was incorrect: AWS us-west-2 is the affected region.":                                                                        false,
		"Our previous update was incorrect, and the issue is not resolved.":                                                                               false,
		"Remaining errors are caused by our own retry logic and will clear shortly.":                                                                      false,
		"Some errors persist due to our own caching layer.":                                                                                               false,
		"A small number of errors remain due to our own retry queue.":                                                                                     false,
		"The slow recovery is due to our own queue backlog.":                                                                                              false,
		"Recovery took longer than expected due to a bug in our own failover code.":                                                                       false,
		"Our last update gave the wrong link to the AWS status page.":                                                                                     false,
		"Some delays are caused by our own rate limits, which we have lowered.":                                                                           false,
		"Our earlier update was incorrect: AWS is still down.":                                                                                            false,
		"The previous update was wrong, AWS is still investigating.":                                                                                      false,
		"Our last update was incorrect, AWS has not yet deployed a fix.":                                                                                  false,
		"Sorry, our last update was wrong: the AWS incident is still open.":                                                                               false,
		"Our previous update incorrectly stated that AWS had deployed a fix.":                                                                             false,
		"Our last update was incorrect: 12% of requests are failing, not 2%.":                                                                             false,
		"Our last update was incorrect. The start time was 14:05 UTC.":                                                                                    false,
		"The previous update was incorrect; we are still seeing errors.":                                                                                  false,
		"Please disregard the previous update, the issue is still ongoing.":                                                                               false,
		"Our previous update was incorrect and we are still working with AWS on a fix.":                                                                   false,
		"Remaining delays are due to a backlog on our side.":                                                                                              false,
		"We were wrong about the scope of the impact caused by this outage.":                                                                              false,
		"The number of failed jobs caused by the outage was incorrect in our last update.":                                                                false,
		"We are sorry for the late notice, which was caused by a mistake on our side.":                                                                    false,
		"AWS is healthy again.":                                                                    false,
		"AWS is no longer experiencing an outage.":                                                 false,
		"Some requests failed due to a bad deploy on our side.":                                    true,
		"The outage affected some customers and was caused by a configuration change on our side.": true,
		"A small number of requests failed because of a bug on our side.":                          true,
		"Some customers saw errors, which were caused by our own deploy.":                          true,
		"The last update incorrectly mentioned AWS.":                                               true,
		"Our previous update incorrectly mentioned an AWS outage.":                                 true,
		"Our previous update incorrectly referenced AWS.":                                          true,
		"Our previous update was incorrect: AWS is not having an outage.":                          true,
		"Our previous update was incorrect: AWS is not down.":                                      true,
		"Our previous update was incorrect; AWS is not affected.":                                  true,
		"Correction: the start time was 14:05 UTC, not 14:15.":                                     false,
		"The previous update listed the wrong region.":                                             false,
		"Errors have dropped since we deployed a mitigation.":                                      false,
		"Errors caused by the outage have dropped since we deployed a mitigation.":                 false,
		"Correction: the affected regions are us-east-1 and us-east-2.":                            false,
		"The last update had a wrong link.":                                                        false,
		"We have made a change on our side to route around it.":                                    false,
		"The provider confirmed the root cause was an internal networking issue.":                  false,
		"Our provider reports the outage was caused by an internal configuration error.":           false,
		"The cloud provider's outage was caused by an internal DNS failure.":                       false,
		"According to the provider, the incident was caused by an internal network change.":        false,
		"The vendor has said this was an internal configuration error.":                            false,
		"They have identified the root cause as an internal networking issue.":                     false,
		"The issue was not with AWS alone, but also with our retry logic.":                         false,
		"The issue was not with AWS S3 but with AWS DynamoDB.":                                     false,
		"There was no AWS outage in eu-west-1; us-east-1 is the affected region.":                  false,
		"AWS is working to restore service, and the retries were caused by our own client.":        false,
		"Correction: AWS is not affected.":                                                         true,
		"Our previous update was incorrect. AWS is still down.":                                    false,
		"The provider told us the fault was an internal routing change.":                           false,
		"Our hosting provider has confirmed an internal hardware failure was behind the errors.":   false,
		"Our upstream vendor attributes this to an internal software bug.":                         false,
		"Their engineers report that the outage was caused by an internal DNS change.":             false,
		"According to AWS, the errors were due to an internal networking problem.":                 false,
		"Our database partner says the root cause was an internal configuration error.":            false,
		"The carrier has identified the cause as an internal switching fault.":                     false,
		"Our third-party host reports this was caused by a faulty change on our side.":             false,
		"Our provider says the problem was on our side of their network.":                          false,
		"They say the outage was caused by their own deploy.":                                      false,
		"We spoke with the vendor. The cause was an internal networking issue.":                    false,
		"AWS has published a summary. The root cause was an internal configuration change.":        false,
		"Their status page is updated. This was an internal error.":                                false,
		"The upstream team has finished its review: the incident was due to an internal bug.":      false,
		"The data center operator reports the outage was caused by an internal power fault.":       false,
		"We have identified the cause as an internal misconfiguration.":                            false,
		"The issue is not only with AWS, but also with our failover logic.":                        false,
		"The errors were not just caused by AWS; our own retry settings made them worse.":          false,
		"This was not solely an AWS issue: a bug on our side also played a part.":                  false,
		"The impact was due in part to our own configuration.":                                     false,
		"Errors were caused by AWS as well as a bug in our own code.":                              false,
		"Our own caching layer also contributed, due to a bug on our side.":                        false,
		"The problem was not with AWS alone.":                                                      false,
		"The issue was not with AWS only; our gateway was caused to fail by it.":                   false,
		"There was no AWS outage in Europe; only customers in the US saw errors.":                  false,
		"The problem was not with AWS EC2 but with AWS Lambda.":                                    false,
		"This was not an issue with AWS CloudFront but with AWS S3.":                               false,
		"There was no AWS outage in us-west-2.":                                                    false,
		"There was no AWS incident before 14:00 UTC.":                                              false,
		"There was no AWS outage yesterday.":                                                       false,
		"AWS was not to blame for the slow recovery.":                                              false,
		"AWS was not responsible for the delay in our alerts.":                                     false,
		"AWS Bedrock is healthy; the errors are with AWS DynamoDB.":                                false,
		"Correction: AWS is not affected in eu-west-1.":                                            false,
		"Correction: AWS Lambda is not affected.":                                                  false,
		"Correction: AWS is operational again.":                                                    false,
		"Correction: the provider confirmed this was an internal networking issue.":                false,
		"AWS has recovered, but slow responses continue because of a bug on our side.":             false,
		"The retries that followed were caused by our own client library.":                         false,
		"Recovery was slowed by a queue, which was due to our own configuration.":                  false,
		"Some customers still see errors because of our own stale cache.":                          false,
		"The backlog is caused by our own workers.":                                                false,
		"AWS has resolved the issue; our remaining errors were caused by our own deploy.":          false,
		"AWS is working on a fix, and latency on our dashboard is due to our own query.":           false,
		"AWS engineers are engaged; separately, sign-in errors were caused by our own change.":     false,
		"We are still in touch with AWS, and the login failures were caused by our own release.":   false,
		"Our earlier update was incorrect. We are still seeing errors.":                            false,
		"Our earlier update was wrong. AWS has not yet recovered.":                                 false,
		"Our last update was incorrect. Errors are still ongoing.":                                 false,
		"Correction: AWS has not recovered yet.":                                                   false,
		"Correction: errors began at 09:00 UTC, not 10:00.":                                        false,
		"Correction: the affected service is the API, not the dashboard.":                          false,
		"Our previous update incorrectly said AWS had resolved the issue.":                         false,
		"The failover to a second region did not work due to a bug on our side.":                   false,
		"Requests to AWS are failing because of the outage.":                                       false,
		"We are moving traffic away from AWS using a change we made to our load balancer.":         false,
		"Error rates are falling thanks to a change on our side.":                                  false,
		"The root cause was a bug in our own code.":                                                true,
		"This was caused by a bad configuration change on our side.":                               true,
		"Correction: the outage was caused by our own deploy.":                                     true,
		"Correction: this was an internal networking issue.":                                       true,
		"Correction: this was an internal deployment error.":                                       true,
		"Correction: AWS was not involved.":                                                        true,
		"Correction: AWS was not the cause.":                                                       true,
		"Correction: AWS is operational.":                                                          true,
		"We have confirmed that AWS was not the cause.":                                            true,
		"AWS was not at fault.":                                                                 true,
		"AWS was not involved in this incident.":                                                true,
		"There was no AWS outage.":                                                              true,
		"There was no AWS outage; our load balancer was misconfigured.":                         true,
		"The issue was not with AWS but with our own DNS records.":                              true,
		"The errors were caused by a change we deployed, not by AWS.":                           true,
		"The errors were due to an expired certificate on our side.":                            true,
		"We first blamed AWS, but the cause was a bug on our side.":                             true,
		"We initially suspected AWS; the errors were in fact caused by our own release.":        true,
		"We earlier pointed to AWS, but this was our fault.":                                    true,
		"Actually, the problem was on our side.":                                                true,
		"The problem turned out to be ours.":                                                    true,
		"Further analysis shows the issue originated in our own systems.":                       true,
		"Our earlier update was incorrect. The cause was a mistake in our own release process.": true,
		"Our earlier update blaming AWS was wrong.":                                             true,
		"We wrongly attributed these errors to AWS.":                                            true,
		"AWS was incorrectly named as the cause.":                                               true,
		"Please disregard our earlier update.":                                                  true,
		"We no longer believe AWS caused this.":                                                 true,
		"The outage was caused by a misconfiguration in our own firewall.":                      true,
		"Upon further review, this incident was due to a faulty migration that we introduced.":  true,
		"AWS is down and our own dashboard is slow because of it.":                              false,
		"The outage at AWS caused errors, which our own retries made worse.":                    false,
		"We were not able to fail over due to a bug on our side.":                               false,
		"AWS remains the cause; the alerting gap was due to our own monitoring.":                false,
		"AWS is the cause. The paging delay was due to a misconfiguration on our end.":          false,
		"The AWS outage exposed a bug in our own failover code.":                                false,
		"Sign-in failed for longer because of a bug in our own session handling.":               false,
		"Some jobs were lost because of a bug on our side during the AWS outage.":               false,
		"Duplicate emails were sent due to a mistake on our side.":                              false,
		"The status page was not updated due to an error on our side.":                          false,
		"We were late to post because of a problem with our own tooling.":                       false,
		"Billing for that window was wrong due to a bug on our side.":                           false,
		"Our status page showed the wrong time due to a bug on our side.":                       false,
		"This was caused by AWS, not by a change on our side.":                                  false,
		"The errors were not caused by our own deploy; AWS is investigating.":                   false,
		"This was not our fault.":                                                               false,
		"We do not believe this was caused by a change on our side.":                            false,
		"If this was caused by our own change we will say so.":                                  false,
		"We are checking whether the errors were caused by our own deploy.":                     false,
		"It is possible that this was caused by a change on our side.":                          false,
		"AWS says the issue was on our side.":                                                   false,
		"Cloudflare reports that errors were due to a change on our side.":                      false,
		"Our earlier update was incorrect about the recovery time.":                             false,
		"Our earlier update was incorrect: the time was 14:00 UTC.":                             false,
		"Correction: AWS us-east-1 is affected, not us-west-2.":                                 false,
		"Correction: AWS has confirmed the outage.":                                             false,
		"Correction: AWS is not the only provider affected.":                                    false,
		"Correction: AWS is not yet operational.":                                               false,
		"AWS was not the only cause.":                                                           false,
		"AWS was not solely to blame.":                                                          false,
		"There was no AWS outage notice on their page until 15:00.":                             false,
		"There was no AWS incident report at the time.":                                         false,
		"The issue was not with AWS IAM.":                                                       false,
		"This was not an AWS issue in all regions.":                                             false,
		"We are not with AWS for email, so that was unaffected.":                                false,
		"The errors were caused by a change we made to our own configuration.":                  true,
		"Root cause: a bad deploy on our side.":                                                 true,
		"Correction: the root cause was our own database migration, not AWS.":                   true,
		"AWS was not at fault; the cause was a bug in our own code.":                            true,
		"We wrongly blamed an upstream provider.":                                               true,
		"The cause turned out to be a misconfiguration on our end.":                             true,
		"Our engineers traced the fault to our own deploy.":                                     true,
		"Correction: AWS S3, not AWS EC2, is the affected service.":                             false,
		"Customers saw errors in their dashboards due to a bug on our side.":                    true,
		"Our previous update was incorrect, the AWS outage is wider than we said.":              false,
	} {
		if got := m.TakesBack(text, "aws") != "" || m.Denies(text, "aws") != ""; got != back {
			t.Errorf("TakesBack(%q) = %v", text, got)
		}

		if got := m.Find(blamed+text, "").Slug; (got == "") != back {
			t.Errorf("Find with %q after it = %q", text, got)
		}

		// Two sentences later as well.
		if got := m.Find(blamed+"We are looking into it. "+text, "").Slug; (got == "") != back {
			t.Errorf("Find with %q two sentences later = %q", text, got)
		}
	}
}
