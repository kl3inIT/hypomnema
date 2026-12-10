package clientcli

import (
	"context"
	"flag"
	"fmt"
	"strconv"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// The commands that set what the gateway counts a model's tokens at (issue #2405): a model's own price, and a
// provider marked free.
func pricesCommands() []command {
	return []command{
		{
			name: "providers free", args: "<name> on|off", min: 2, max: 2,
			summary: "mark a provider free, so its models cost 0 unless a model sets its own price (owner)",
			flags:   jsonFlag, run: providersFree,
		},
		{
			name: "models price", args: "<gateway model>", min: 1, max: 1,
			summary: "set a gateway model's own price in dollars per million tokens, 0 included, or --clear it (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("input", "", "dollars per million input tokens")
				fs.String("output", "", "dollars per million output tokens")
				fs.String("cache-read", "", "dollars per million tokens read from the cache (default: the input's)")
				fs.String("cache-write", "", "dollars per million tokens written to the cache (default: the input's)")
				fs.Bool("clear", false, "take the model's own price off: the free provider, the book or its name decide")
				jsonFlag(fs)
			},
			run: modelsPrice,
		},
	}
}

func providersFree(ctx context.Context, e *env, fs *flag.FlagSet) error {
	name := fs.Arg(0)

	var free bool

	switch fs.Arg(1) {
	case "on":
		free = true
	case "off":
	default:
		return fmt.Errorf("%w: providers free <name> on|off", ErrUsage)
	}

	resp, err := e.api.SetProviderFreeWithResponse(ctx, name, openapi.ProviderFree{Free: free})
	if err != nil {
		return fmt.Errorf("marking provider %s free: %w", name, err)
	}

	if resp.JSON200 == nil {
		return apiError("marking provider "+name+" free", resp.StatusCode(), resp.JSONDefault)
	}

	p := resp.JSON200

	return e.print(fs, p, func() {
		if p.Free {
			e.printf("provider %s is free: its models cost 0 unless a model sets its own price\n", p.Name)
		} else {
			e.printf("provider %s is priced\n", p.Name)
		}
	})
}

// modelsPrice sets a gateway model's own price and keeps the rest of what its YAML sets: the API takes every setting
// at once, so the ones the model sets are read first.
func modelsPrice(ctx context.Context, e *env, fs *flag.FlagSet) error {
	name := fs.Arg(0)

	// --clear sends no price, which takes the model's own off.
	var price *openapi.GatewayModelPriceSettings

	if boolean(fs, "clear") {
		for _, f := range priceFlagNames {
			if str(fs, f) != "" {
				return errPriceUsage
			}
		}
	} else {
		p, err := priceFlags(fs)
		if err != nil {
			return err
		}

		price = p
	}

	list, err := e.api.ListGatewayModelsWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("listing gateway models: %w", err)
	}

	if list.JSON200 == nil {
		return apiError("listing gateway models", list.StatusCode(), list.JSONDefault)
	}

	var settings *openapi.GatewayModelSettings

	for _, m := range list.JSON200.Data {
		if m.Name == name {
			s := settingsSet(m.Attributes)
			settings = &s
		}
	}

	if settings == nil {
		return fmt.Errorf("no gateway model %q", name)
	}

	settings.Price = price

	resp, err := e.api.SetGatewayModelAttributesWithResponse(ctx, name, *settings)
	if err != nil {
		return fmt.Errorf("setting the price of %s: %w", name, err)
	}

	if resp.JSON200 == nil {
		return apiError("setting the price of "+name, resp.StatusCode(), resp.JSONDefault)
	}

	m := resp.JSON200

	return e.print(fs, m, func() {
		p := m.Attributes.Price
		if p == nil {
			e.printf("%s has no price: its usage stays unpriced\n", m.Name)

			return
		}

		e.printf("%s: $%v in, $%v out per million tokens (%s)\n", m.Name, p.Input, p.Output, p.Source)
	})
}

var errPriceUsage = fmt.Errorf("%w: models price <gateway model> --input D --output D [--cache-read D] "+
	"[--cache-write D] | --clear", ErrUsage)

var priceFlagNames = []string{"input", "output", "cache-read", "cache-write"}

// priceFlags is the price --input, --output and the cache flags set.
func priceFlags(fs *flag.FlagSet) (*openapi.GatewayModelPriceSettings, error) {
	var p [4]*float64

	for i, f := range priceFlagNames {
		v := str(fs, f)
		if v == "" {
			continue
		}

		d, err := strconv.ParseFloat(v, 64)
		if err != nil || d < 0 {
			return nil, fmt.Errorf("%w: --%s is dollars per million tokens, 0 or more", ErrUsage, f)
		}

		p[i] = &d
	}

	if p[0] == nil || p[1] == nil {
		return nil, errPriceUsage
	}

	return &openapi.GatewayModelPriceSettings{Input: *p[0], Output: *p[1], CacheRead: p[2], CacheWrite: p[3]}, nil
}

// settingsSet are the settings a model's own YAML sets, as its attributes say: each value whose source is "set".
func settingsSet(a openapi.GatewayModelAttributes) openapi.GatewayModelSettings {
	var out openapi.GatewayModelSettings

	if a.ContextWindow.Source == openapi.GatewayModelSourceSet {
		out.ContextWindow = a.ContextWindow.Value
	}

	if a.MaxOutput.Source == openapi.GatewayModelSourceSet {
		out.MaxOutput = a.MaxOutput.Value
	}

	if a.Input.Source == openapi.GatewayModelSourceSet {
		out.Input = a.Input.Value
	}

	if a.Reasoning.Source == openapi.GatewayModelSourceSet {
		out.Reasoning = a.Reasoning.Value
	}

	if a.Efforts.Source == openapi.GatewayModelSourceSet {
		out.Efforts = a.Efforts.Value
	}

	if p := a.Price; p != nil && p.Source == openapi.GatewayModelPriceSourceSet {
		out.Price = &openapi.GatewayModelPriceSettings{
			Input: p.Input, Output: p.Output, CacheRead: p.CacheRead, CacheWrite: p.CacheWrite,
		}
	}

	return out
}
