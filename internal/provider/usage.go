// SPDX-License-Identifier: Apache-2.0

package provider

import "context"

// UsageReport is one single-turn call's token counts (G14 seat usage: the
// planner and judge seats call the provider directly, outside the pane's
// usage path, so the provider reports them). Known is false when the
// response carried none.
type UsageReport struct {
	Provider, Model                            string
	InTokens, OutTokens, CacheRead, CacheWrite int
	Known                                      bool
}

// UsageCompleter is a Provider that can tell a call's tokens.
type UsageCompleter interface {
	CompleteUsage(ctx context.Context, prompt string) (string, UsageReport, error)
}

// HasUsage reports whether p can tell its tokens.
func HasUsage(p Provider) bool {
	switch q := p.(type) {
	case *usageProvider:
		return HasUsage(q.inner)
	case *sanitizedProvider:
		return HasUsage(q.inner)
	}
	_, ok := p.(UsageCompleter)
	return ok
}

// WithUsage wraps p so every call whose tokens are known is reported. A
// provider that cannot tell them answers as before, and nothing is reported:
// never a made-up zero.
func WithUsage(p Provider, report func(UsageReport)) Provider {
	if p == nil {
		return nil
	}
	return &usageProvider{inner: p, report: report}
}

type usageProvider struct {
	inner  Provider
	report func(UsageReport)
}

func (u *usageProvider) Name() string { return u.inner.Name() }

func (u *usageProvider) Complete(ctx context.Context, prompt string) (string, error) {
	out, rep, err := completeUsage(ctx, u.inner, prompt)
	if rep.Known && u.report != nil {
		u.report(rep)
	}
	return out, err
}

func (u *usageProvider) CompleteUsage(ctx context.Context, prompt string) (string, UsageReport, error) {
	out, rep, err := completeUsage(ctx, u.inner, prompt)
	if rep.Known && u.report != nil {
		u.report(rep)
	}
	return out, rep, err
}

// completeUsage calls CompleteUsage where p has it, else Complete.
func completeUsage(ctx context.Context, p Provider, prompt string) (string, UsageReport, error) {
	if uc, ok := p.(UsageCompleter); ok {
		return uc.CompleteUsage(ctx, prompt)
	}
	out, err := p.Complete(ctx, prompt)
	return out, UsageReport{}, err
}
