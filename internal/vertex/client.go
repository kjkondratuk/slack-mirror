// Package vertex wraps the Google GenAI Go SDK (Vertex AI backend) behind a
// narrow interface. The embedder and query engine consume Client; tests use
// FakeClient so they don't need real Vertex access.
package vertex

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/genai"
)

// Client is the narrow interface consumed by the embedder and query engine.
type Client interface {
	// Embed returns one vector per input text, in input order. The vector
	// dimensionality is determined by the underlying model (e.g. 768 for
	// text-embedding-004 by default).
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	// Rewrite calls the generative model with a fixed system prompt and
	// returns the raw JSON response (caller parses into model.QueryPlan).
	Rewrite(ctx context.Context, userQuery string) (string, error)
	// Close releases any client-held resources. Safe to call multiple times.
	Close() error
}

type gcpClient struct {
	gen        *genai.Client
	embedModel string
	genModel   string
}

// New constructs a Vertex-backed Client using Application Default Credentials.
// project and location are required; embedModel and genModel are the model
// resource names to invoke (e.g. "text-embedding-004", "gemini-2.0-flash-001").
func New(ctx context.Context, project, location, embedModel, genModel string) (Client, error) {
	if project == "" {
		return nil, errors.New("vertex: project is required")
	}
	if location == "" {
		return nil, errors.New("vertex: location is required")
	}
	c, err := genai.NewClient(ctx, &genai.ClientConfig{
		Backend:  genai.BackendVertexAI,
		Project:  project,
		Location: location,
	})
	if err != nil {
		return nil, fmt.Errorf("vertex client: %w", err)
	}
	return &gcpClient{gen: c, embedModel: embedModel, genModel: genModel}, nil
}

// Close is a no-op — the underlying google.golang.org/genai Client does not
// currently expose a Close method. Retained on the interface so callers can
// treat lifecycle uniformly and so a future SDK version can be wired through.
func (c *gcpClient) Close() error { return nil }

func (c *gcpClient) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	contents := make([]*genai.Content, len(texts))
	for i, t := range texts {
		contents[i] = genai.NewContentFromText(t, genai.RoleUser)
	}
	resp, err := c.gen.Models.EmbedContent(ctx, c.embedModel, contents, nil)
	if err != nil {
		return nil, fmt.Errorf("vertex embed: %w", err)
	}
	if len(resp.Embeddings) != len(texts) {
		return nil, fmt.Errorf("vertex embed: got %d embeddings, want %d", len(resp.Embeddings), len(texts))
	}
	out := make([][]float32, len(resp.Embeddings))
	for i, e := range resp.Embeddings {
		out[i] = append([]float32(nil), e.Values...)
	}
	return out, nil
}

const rewriteSystemPrompt = `You translate a Slack user's natural-language query into a JSON search plan.
Return ONLY the JSON, no prose. Fields:
- semantic_query (string, required): the topical query, stripped of filter words.
- author (string, optional): a person's name if the user filtered by author.
- channel (string, optional): a channel name if the user filtered by channel.
- after (string, YYYY-MM-DD, optional): messages after this date inclusive.
- before (string, YYYY-MM-DD, optional): messages before this date inclusive.
Do not invent filters — leave a field out if the user didn't say it.`

func (c *gcpClient) Rewrite(ctx context.Context, userQuery string) (string, error) {
	cfg := &genai.GenerateContentConfig{
		SystemInstruction: genai.NewContentFromText(rewriteSystemPrompt, genai.RoleModel),
		ResponseMIMEType:  "application/json",
	}
	resp, err := c.gen.Models.GenerateContent(ctx, c.genModel, genai.Text(userQuery), cfg)
	if err != nil {
		return "", fmt.Errorf("vertex rewrite: %w", err)
	}
	if resp == nil || len(resp.Candidates) == 0 {
		return "", errors.New("vertex rewrite: empty response")
	}
	if text := resp.Text(); text != "" {
		return text, nil
	}
	return "", errors.New("vertex rewrite: no text in response")
}

// FakeClient satisfies Client for tests. Only the fields set are exercised;
// unset function fields will panic if called.
type FakeClient struct {
	EmbedFn   func(ctx context.Context, texts []string) ([][]float32, error)
	RewriteFn func(ctx context.Context, q string) (string, error)
}

func (f *FakeClient) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	return f.EmbedFn(ctx, texts)
}

func (f *FakeClient) Rewrite(ctx context.Context, q string) (string, error) {
	return f.RewriteFn(ctx, q)
}

func (f *FakeClient) Close() error { return nil }
