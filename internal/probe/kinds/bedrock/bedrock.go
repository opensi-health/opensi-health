// Package bedrock probes Amazon Bedrock with ConverseStream. Requests are
// signed here and the binary event stream is decoded here, so the module
// does not need the AWS SDK.
package bedrock

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kit"
)

const (
	// Kind is the catalog name of this prober.
	Kind = "llm.bedrock"

	// service is the SigV4 signing name of both the runtime and the control
	// plane.
	service = "bedrock"

	defaultRegionEnv = "AWS_REGION"
	defaultRegion    = "us-east-1"

	secretEnv = "AWS_SECRET_ACCESS_KEY"
	tokenEnv  = "AWS_SESSION_TOKEN"
)

func init() { probe.Register(Kind, New) }

type prober struct{ d probe.Deps }

// New builds the prober.
func New(d probe.Deps) probe.Prober { return &prober{d: d} }

func (*prober) Kind() string { return Kind }

func (p *prober) Probe(ctx context.Context, m *catalog.Monitor) probe.Result {
	c := creds{id: p.d.Getenv(m.KeyEnv), secret: p.d.Getenv(secretEnv), token: p.d.Getenv(tokenEnv)}
	if c.id == "" || c.secret == "" {
		return kit.Refuse(p.d, m)
	}

	region := p.region(m)

	if m.Mode == catalog.ModeLiveness {
		return p.liveness(ctx, m, c, region)
	}

	return p.inference(ctx, m, c, region)
}

func (p *prober) region(m *catalog.Monitor) string {
	env := m.RegionEnv
	if env == "" {
		env = defaultRegionEnv
	}

	if region := p.d.Getenv(env); region != "" {
		return region
	}

	return defaultRegion
}

// endpoint is the catalog base URL when one is set (tests, VPC endpoints),
// else the regional AWS host for the given subdomain.
func endpoint(d probe.Deps, m *catalog.Monitor, sub, region string) string {
	if base := kit.Base(d, m); base != "" {
		return base
	}

	return "https://" + sub + "." + region + ".amazonaws.com"
}

// liveness lists foundation models on the control plane. Bedrock has no
// unauthenticated or free runtime call, and this is the cheapest signed GET
// that proves the regional API is answering. It needs the
// bedrock:ListFoundationModels permission; without it the result is an auth
// error, which is counted as ours and not as an outage.
func (p *prober) liveness(ctx context.Context, m *catalog.Monitor, c creds, region string) probe.Result {
	target := endpoint(p.d, m, "bedrock", region) + "/foundation-models"

	return kit.Live(ctx, p.d, m, func(ctx context.Context) (*http.Request, error) {
		req, err := kit.Request(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}

		sign(req, nil, c, region, service, p.d.Now())

		return req, nil
	})
}

func (p *prober) inference(ctx context.Context, m *catalog.Monitor, c creds, region string) probe.Result {
	ctx, cancel := context.WithTimeout(ctx, probe.ProbeTimeout)
	defer cancel()

	r, start := kit.Start(p.d, m)

	// No temperature: Claude models on Bedrock reject sampling parameters.
	payload, _ := json.Marshal(map[string]any{
		"messages": []map[string]any{{
			"role":    "user",
			"content": []map[string]string{{"text": probe.Prompt}},
		}},
		"inferenceConfig": map[string]int{"maxTokens": probe.TokenLimit(m)},
	})

	req, err := converseRequest(ctx, endpoint(p.d, m, "bedrock-runtime", region), m.Target, payload)
	if err != nil {
		return kit.Finish(p.d, r, start, probe.BadResponse)
	}

	sign(req, payload, c, region, service, p.d.Now())

	resp, release, err := p.d.Client.Do(req)
	if err != nil {
		kit.Unanswered(&r, m, err)

		return kit.Finish(p.d, r, start, kit.Classify(ctx, err))
	}

	r.HTTP = uint16(resp.StatusCode)

	if class := kit.InferStatus(resp.StatusCode); class != probe.OK {
		release()

		return kit.Finish(p.d, r, start, class)
	}

	var (
		text   strings.Builder
		frames int
		cut    bool
		failed probe.ErrClass
		usage  probe.Usage
	)

read:
	for {
		msg, rerr := readMessage(resp.Body)
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				err = rerr
			}

			break
		}

		if msg.headers[":message-type"] == "exception" {
			failed = exceptionClass(msg.headers[":exception-type"])

			break
		}

		switch msg.headers[":event-type"] {
		case "contentBlockDelta":
			piece := deltaText(msg.payload)
			if piece == "" {
				continue
			}

			if frames == 0 {
				r.TTFT = p.d.Now().Sub(start)
			}

			frames++

			if frames <= probe.MaxTokens {
				text.WriteString(piece)
			}
		case "messageStop":
			cut = cut || kit.Cut(msg.payload)
		case "metadata":
			// The last event: what the call used.
			usage.Read(msg.payload)

			break read
		}
	}

	r.Charge(m, usage, err == nil)

	// The answer was complete; only the count that follows it was lost.
	if frames >= probe.MaxTokens {
		err = nil
	}

	class := kit.Verdict(ctx, text.String(), frameErr(err), cut)
	if class != probe.OK && failed != probe.OK {
		class = failed
	}

	r = kit.Finish(p.d, r, start, class)

	// As with server-sent events: stop the stream before draining it.
	cancel()
	release()

	return r
}

// frameErr leaves transport errors alone and turns a malformed frame into
// "no error", so that the verdict for it is a bad response.
func frameErr(err error) error {
	if errors.Is(err, errFrame) {
		return nil
	}

	return err
}

// converseRequest builds the ConverseStream call. The model ID is one path
// segment and is escaped strictly: IDs carry ':' and ARNs carry '/'.
func converseRequest(ctx context.Context, base, model string, payload []byte) (*http.Request, error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}

	prefix := strings.TrimRight(u.EscapedPath(), "/")
	u.Path = strings.TrimRight(u.Path, "/") + "/model/" + model + "/converse-stream"
	u.RawPath = prefix + "/model/" + uriEncode(model) + "/converse-stream"

	req, err := kit.Request(ctx, http.MethodPost, u.String(), payload)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Accept", "application/vnd.amazon.eventstream")

	return req, nil
}

// deltaText returns the reply text of a contentBlockDelta event. Reasoning
// deltas use a different field and are not a reply.
func deltaText(payload []byte) string {
	var ev struct {
		Delta struct {
			Text string `json:"text"`
		} `json:"delta"`
	}

	if json.Unmarshal(payload, &ev) != nil {
		return ""
	}

	return ev.Delta.Text
}

// exceptionClass maps an in-stream exception to a class. The HTTP status is
// already 200 by the time one of these arrives.
func exceptionClass(kind string) probe.ErrClass {
	switch kind {
	case "throttlingException":
		return probe.RateLimited
	case "internalServerException", "modelStreamErrorException", "serviceUnavailableException":
		return probe.ServerError
	case "modelTimeoutException":
		return probe.Timeout
	}

	return probe.BadResponse
}
