package clientcli

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// The owner's view of tokens by billing class and of the first request's size (issue #2518).
func usageCommands() []command {
	return []command{
		{
			name: "usage tokens",
			summary: "tokens by billing class per role and per Bot, and the size of the first request of each new " +
				"Dispatch and chat (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("period", "7d", "the period: 24h, 7d or 30d")
				jsonFlag(fs)
			},
			run: usageTokens,
		},
	}
}

func usageTokens(ctx context.Context, e *env, fs *flag.FlagSet) error {
	period := openapi.GetGatewayTokenAccountingParamsPeriod(str(fs, "period"))
	if !period.Valid() {
		return fmt.Errorf("%w: --period is 24h, 7d or 30d", ErrUsage)
	}

	resp, err := e.api.GetGatewayTokenAccountingWithResponse(ctx,
		&openapi.GetGatewayTokenAccountingParams{Period: period})
	if err != nil {
		return fmt.Errorf("reading token accounting: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("reading token accounting", resp.StatusCode(), resp.JSONDefault)
	}

	r := resp.JSON200

	return e.print(fs, r, func() {
		const classes = "requests\tinput\tcache_write_5m\tcache_write_1h\tcache_read\toutput\tcost_usd\tnotes"

		e.printf("Tokens by billing class, %s to %s\n", r.Since.Format("2006-01-02 15:04"),
			r.Until.Format("2006-01-02 15:04 MST"))
		e.printf("role\truntime\tmodel\t%s\n", classes)

		for _, x := range r.Roles {
			e.printf("%s\t%s\t%s\t%s\n", x.Role, x.Runtime, x.Model, tokenClasses(x.Requests, x.Input,
				x.CacheWrite5m, x.CacheWrite1h, x.CacheRead, x.Output, x.CostMicros, x.Reported, x.Estimated, x.Unpriced))
		}

		e.printf("\nbot\tmodel\t%s\n", classes)

		for _, x := range r.Bots {
			e.printf("%s\t%s\t%s\n", cmp.Or(x.Bot, x.BotId), x.Model, tokenClasses(x.Requests, x.Input,
				x.CacheWrite5m, x.CacheWrite1h, x.CacheRead, x.Output, x.CostMicros, x.Reported, x.Estimated, x.Unpriced))
		}

		const sizes = "measured\tunmeasured\tmedian\tp25\tp75\tmedian_cache_read\tmedian_cache_write"

		e.printf("\nFirst request of each new Dispatch, prompt tokens\nrole\truntime\tmodel\t%s\n", sizes)

		for _, x := range r.FirstRequestsWorkers {
			e.printf("%s\t%s\t%s\t%s\n", val(x.Role), val(x.Runtime), cmp.Or(x.Model, "-"), firstSizes(x))
		}

		e.printf("\nFirst request of each new Bot chat, prompt tokens\nbot\tmodel\t%s\n", sizes)

		for _, x := range r.FirstRequestsBots {
			e.printf("%s\t%s\t%s\n", cmp.Or(val(x.Bot), val(x.BotId)), cmp.Or(x.Model, "-"), firstSizes(x))
		}
	})
}

func tokenClasses(requests, input, write5m, write1h, read, output, cost, reported, estimated, unpriced int64) string {
	var notes []string
	if reported > 0 {
		notes = append(notes, fmt.Sprintf("%d reported by the node", reported))
	}

	if estimated > 0 {
		notes = append(notes, fmt.Sprintf("%d estimated", estimated))
	}

	if unpriced > 0 {
		notes = append(notes, fmt.Sprintf("%d unpriced", unpriced))
	}

	return fmt.Sprintf("%d\t%d\t%d\t%d\t%d\t%d\t%.2f\t%s", requests, input, write5m, write1h, read, output,
		float64(cost)/1e6, cmp.Or(strings.Join(notes, ", "), "-"))
}

func firstSizes(x openapi.GatewayFirstRequests) string {
	return fmt.Sprintf("%d\t%d\t%d\t%d\t%d\t%d\t%d", x.Measured, x.Unmeasured, x.Median, x.P25, x.P75,
		x.MedianCacheRead, x.MedianCacheWrite)
}
