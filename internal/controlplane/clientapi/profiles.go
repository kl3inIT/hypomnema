package clientapi

import (
	"context"
	"fmt"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Profiles, providers and models (issue #42). Every token reads them, so a
// coordinator sees its choices. The owner applies a profile, and the Bot
// coordinator from its chat (setupchanges.go); a provider, and deleting a
// profile, only the owner.

// ListProfiles returns every profile at its current version.
func (s *Server) ListProfiles(ctx context.Context, _ openapi.ListProfilesRequestObject,
) (openapi.ListProfilesResponseObject, error) {
	profiles, err := s.svc.Profiles().ListProfiles(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.ListProfiles200JSONResponse(toProfileList(profiles)), nil
}

// GetProfile returns a profile at its current version.
func (s *Server) GetProfile(ctx context.Context, req openapi.GetProfileRequestObject,
) (openapi.GetProfileResponseObject, error) {
	p, err := s.svc.Profiles().GetProfile(ctx, req.Name)
	if err != nil {
		return nil, err
	}

	out := toProfile(p)
	out.ToolAccess, err = s.toolAccess(ctx, nil, p.Runtime, p.ToolSwitches())
	if err != nil {
		return nil, err
	}

	return openapi.GetProfile200JSONResponse(out), nil
}

// ApplyProfile stores a profile's YAML: 201 for a new version, 200 when the
// source equals the current one.
func (s *Server) ApplyProfile(ctx context.Context, req openapi.ApplyProfileRequestObject,
) (openapi.ApplyProfileResponseObject, error) {
	chat, err := setupChat(principal(ctx))
	if err != nil {
		return nil, err
	}

	var (
		p       profilestore.Profile
		created bool
	)

	if chat == "" {
		p, created, err = s.svc.Profiles().ApplyProfile(ctx, req.Name, req.Body.Source)
	} else {
		p, created, err = s.svc.ApplyProfileFromChat(ctx, chat, req.Name, req.Body.Source)
	}

	if err != nil {
		return nil, err
	}

	if created {
		return openapi.ApplyProfile201JSONResponse(toProfile(p)), nil
	}

	return openapi.ApplyProfile200JSONResponse(toProfile(p)), nil
}

// RestoreProfileVersion applies one of a profile's versions again, as ApplyProfile: the owner, or the main Bot from
// its chat.
func (s *Server) RestoreProfileVersion(ctx context.Context, req openapi.RestoreProfileVersionRequestObject,
) (openapi.RestoreProfileVersionResponseObject, error) {
	chat, err := setupChat(principal(ctx))
	if err != nil {
		return nil, err
	}

	p, created, err := s.svc.RestoreProfileVersion(ctx, chat, req.Name, req.VersionId)
	if err != nil {
		return nil, err
	}

	if created {
		return openapi.RestoreProfileVersion201JSONResponse(toProfile(p)), nil
	}

	return openapi.RestoreProfileVersion200JSONResponse(toProfile(p)), nil
}

// DeleteProfile deletes a profile; only the owner (policy.go). One never used
// goes, one used before is marked deleted (issue #485).
func (s *Server) DeleteProfile(ctx context.Context, req openapi.DeleteProfileRequestObject,
) (openapi.DeleteProfileResponseObject, error) {
	if err := s.svc.Profiles().DeleteProfile(ctx, req.Name); err != nil {
		return nil, err
	}

	return openapi.DeleteProfile204Response{}, nil
}

// ListProfileVersions returns a profile's versions, newest first.
func (s *Server) ListProfileVersions(ctx context.Context, req openapi.ListProfileVersionsRequestObject,
) (openapi.ListProfileVersionsResponseObject, error) {
	versions, err := s.svc.Profiles().ListProfileVersions(ctx, req.Name)
	if err != nil {
		return nil, err
	}

	return openapi.ListProfileVersions200JSONResponse(toProfileList(versions)), nil
}

// ListProviders returns the providers with their models.
func (s *Server) ListProviders(ctx context.Context, _ openapi.ListProvidersRequestObject,
) (openapi.ListProvidersResponseObject, error) {
	providers, err := s.svc.Profiles().ListProviders(ctx)
	if err != nil {
		return nil, err
	}

	// A free-only OpenRouter provider's models are each looked up in its catalog, its accounts read once for the
	// whole list (issue #1582).
	ctx = subscription.WithAccountsRead(ctx)

	out := openapi.ListProviders200JSONResponse{Data: make([]openapi.Provider, 0, len(providers))}
	for _, p := range providers {
		out.Data = append(out.Data, s.toProvider(ctx, p))
	}

	return out, nil
}

func (s *Server) privateProvidersAllowed() bool {
	if s.allowPrivateProviders {
		return true
	}

	for _, env := range []string{"HYPOMNEMA_ALLOW_PRIVATE_PROVIDERS", "ALLOW_PRIVATE_NETWORKING"} {
		v := strings.TrimSpace(strings.ToLower(os.Getenv(env)))
		if v == "1" || v == "true" || v == "yes" {
			return true
		}
	}

	return false
}

// ApplyProvider stores a provider's YAML and its models.
func (s *Server) ApplyProvider(ctx context.Context, req openapi.ApplyProviderRequestObject,
) (openapi.ApplyProviderResponseObject, error) {
	var urlCheck struct {
		BaseURL string `yaml:"base_url"`
	}
	if err := yaml.Unmarshal([]byte(req.Body.Source), &urlCheck); err == nil && urlCheck.BaseURL != "" {
		if err := profilestore.ValidateProviderURL(urlCheck.BaseURL, s.privateProvidersAllowed()); err != nil {
			return nil, err
		}
	}

	p, err := s.svc.Profiles().ApplyProvider(ctx, req.Name, req.Body.Source)
	if err != nil {
		return nil, err
	}

	return openapi.ApplyProvider200JSONResponse(s.toProvider(ctx, p)), nil
}

// ValidateProvider tests connectivity and credentials for a compatible provider; only the owner.
func (s *Server) ValidateProvider(ctx context.Context, req openapi.ValidateProviderRequestObject,
) (openapi.ValidateProviderResponseObject, error) {
	if s.compatibleProviders == nil {
		return nil, fmt.Errorf("%w: compatible provider validation is not configured", modelgateway.ErrUnavailable)
	}

	probeReq := modelgateway.ValidateProviderRequest{
		Kind:    string(req.Body.Kind),
		BaseURL: req.Body.BaseUrl,
	}
	if req.Body.ApiType != nil {
		probeReq.APIType = string(*req.Body.ApiType)
	}
	if req.Body.ApiKey != nil {
		probeReq.APIKey = *req.Body.ApiKey
	}
	if req.Body.ApiKeyRef != nil {
		probeReq.APIKeyRef = *req.Body.ApiKeyRef
	}
	if req.Body.TestModel != nil {
		probeReq.TestModel = *req.Body.TestModel
	}
	if req.Body.CustomHeaders != nil {
		probeReq.CustomHeaders = *req.Body.CustomHeaders
	}

	res := s.compatibleProviders.ValidateCompatibleProvider(ctx, probeReq)

	out := openapi.ValidateProviderResult{
		Valid: res.Valid,
	}
	if res.Error != "" {
		out.Error = ptr(res.Error)
	}
	if res.Method != "" {
		out.Method = ptr(res.Method)
	}
	if res.ModelsCount > 0 {
		out.ModelsCount = &res.ModelsCount
	}

	return openapi.ValidateProvider200JSONResponse(out), nil
}

// DiscoverProviderModels fetches upstream /models for a saved compatible provider; only the owner.
func (s *Server) DiscoverProviderModels(ctx context.Context, req openapi.DiscoverProviderModelsRequestObject,
) (openapi.DiscoverProviderModelsResponseObject, error) {
	if s.compatibleProviders == nil {
		return nil, fmt.Errorf("%w: compatible provider discovery is not configured", modelgateway.ErrUnavailable)
	}

	models, err := s.compatibleProviders.DiscoverCompatibleModels(ctx, req.Name)
	if err != nil {
		return nil, err
	}

	if models == nil {
		models = []string{}
	}

	return openapi.DiscoverProviderModels200JSONResponse{Models: models}, nil
}

// HideProviderModel hides one of a provider's models from the lists offered to clients and pickers; only the owner
// (issue #1401). The model is still served.
func (s *Server) HideProviderModel(ctx context.Context, req openapi.HideProviderModelRequestObject,
) (openapi.HideProviderModelResponseObject, error) {
	p, err := s.svc.Profiles().HideModel(ctx, req.Name, req.Model)
	if err != nil {
		return nil, err
	}

	return openapi.HideProviderModel200JSONResponse(s.toProvider(ctx, p)), nil
}

// ShowProviderModel shows a hidden model of a provider again; only the owner (issue #1401).
func (s *Server) ShowProviderModel(ctx context.Context, req openapi.ShowProviderModelRequestObject,
) (openapi.ShowProviderModelResponseObject, error) {
	p, err := s.svc.Profiles().ShowModel(ctx, req.Name, req.Model)
	if err != nil {
		return nil, err
	}

	return openapi.ShowProviderModel200JSONResponse(s.toProvider(ctx, p)), nil
}

// SetProviderFree marks a provider free, or not; only the owner (issue #2405). A free provider's models cost 0 in the
// gateway's usage unless a model sets its own price.
func (s *Server) SetProviderFree(ctx context.Context, req openapi.SetProviderFreeRequestObject,
) (openapi.SetProviderFreeResponseObject, error) {
	p, err := s.svc.Profiles().SetFree(ctx, req.Name, req.Body.Free)
	if err != nil {
		return nil, err
	}

	return openapi.SetProviderFree200JSONResponse(s.toProvider(ctx, p)), nil
}

// SetProviderFreeModelsOnly turns an OpenRouter provider's "free models only" option on or off; only the owner
// (issue #2684). Its list is then made again from OpenRouter's catalog, as OmniRoute syncs a connection's models again
// when the option changes (EditConnectionModal.tsx:871-872).
func (s *Server) SetProviderFreeModelsOnly(ctx context.Context, req openapi.SetProviderFreeModelsOnlyRequestObject,
) (openapi.SetProviderFreeModelsOnlyResponseObject, error) {
	p, err := s.svc.Profiles().SetFreeModelsOnly(ctx, req.Name, req.Body.FreeModelsOnly)
	if err != nil {
		return nil, err
	}

	if s.providerModels != nil {
		if runtime, ok := profilestore.SubscriptionRuntime(p.Kind); ok {
			s.providerModels.UpdateRuntime(ctx, runtime)

			if p, err = s.svc.Profiles().GetProvider(ctx, req.Name); err != nil {
				return nil, err
			}
		}
	}

	return openapi.SetProviderFreeModelsOnly200JSONResponse(s.toProvider(ctx, p)), nil
}

// DeleteProvider removes a provider and its models; only the owner (policy.go, issue #610).
func (s *Server) DeleteProvider(ctx context.Context, req openapi.DeleteProviderRequestObject,
) (openapi.DeleteProviderResponseObject, error) {
	if err := s.svc.Profiles().DeleteProvider(ctx, req.Name); err != nil {
		return nil, err
	}

	return openapi.DeleteProvider204Response{}, nil
}

// ListModels returns every model with its provider.
func (s *Server) ListModels(ctx context.Context, _ openapi.ListModelsRequestObject,
) (openapi.ListModelsResponseObject, error) {
	models, err := s.svc.Profiles().ListModels(ctx)
	if err != nil {
		return nil, err
	}

	// A subscription's model takes the full name its vendor lists it by (issue #1750), its accounts read once for
	// the whole list (issue #1582).
	ctx = subscription.WithAccountsRead(ctx)

	providers, err := s.svc.Profiles().ListProviders(ctx)
	if err != nil {
		return nil, err
	}

	freeOnly := map[string]bool{}
	for _, p := range providers {
		freeOnly[p.Name] = s.freeOnly(p)
	}

	out := openapi.ListModels200JSONResponse{Data: make([]openapi.Model, 0, len(models))}
	for _, m := range models {
		if freeOnly[m.Provider] && !s.gatewayModels.OpenRouterFree(ctx, m.Name) {
			continue
		}

		model := openapi.Model{Provider: m.Provider, Name: m.Name, Kind: m.Kind, Hidden: m.Hidden}
		if s.gatewayModels != nil {
			if name, ok := s.gatewayModels.ServedName(ctx, m.Kind, m.Name); ok {
				model.DisplayName = &name
			}
		}

		out.Data = append(out.Data, model)
	}

	return out, nil
}

func toProfile(p profilestore.Profile) openapi.Profile {
	out := openapi.Profile{
		Name: p.Name, Description: p.Description, VersionId: p.VersionID, Version: p.Version, Runtime: p.Runtime,
		Provider: ptr(p.Provider),
		Model:    ptr(p.Model), Effort: ptr(p.Effort), Source: p.Source,
		Instructions: p.Instructions,
		Fallbacks:    append([]string{}, p.Fallbacks...), Skills: append([]string{}, p.Skills...),
		SkillsOff: append([]string{}, p.SkillsOff...), Tools: append([]string{}, p.Tools...),
		Preset: openapi.ToolPreset(p.Preset), ToolsOff: append([]string{}, p.ToolsOff...), CreatedAt: p.CreatedAt,
		CpuRequestMillis: ptr(p.CPURequestMillis), MemoryRequestBytes: ptr(p.MemoryRequestBytes),
		MemoryLimitBytes: ptr(p.MemoryLimitBytes),
	}

	if a := p.Availability; a != nil {
		out.Available = &a.Available
		out.AvailableAt = a.At

		if a.Reason != "" {
			reason := openapi.ProfileUnavailableReason(a.Reason)
			out.UnavailableReason = &reason
		}
	}

	return out
}

func toProfileList(profiles []profilestore.Profile) openapi.ProfileList {
	out := openapi.ProfileList{Data: make([]openapi.Profile, 0, len(profiles))}
	for _, p := range profiles {
		out.Data = append(out.Data, toProfile(p))
	}

	return out
}

// toProvider is a provider as the API shows it: a free-only OpenRouter provider with only the models OpenRouter's
// catalog says are free (offered).
func (s *Server) toProvider(ctx context.Context, p profilestore.Provider) openapi.Provider {
	if s.freeOnly(p) {
		p.Models = s.offered(ctx, p.Models)
		p.HiddenModels = s.offered(ctx, p.HiddenModels)
	}

	return providerOut(p)
}

// freeOnly says the API lists only a provider's free models: an OpenRouter provider with "free models only" on
// (issue #2684), when the gateway can say which are free.
func (s *Server) freeOnly(p profilestore.Provider) bool {
	return p.Kind == profilestore.ProviderOpenRouter && p.FreeModelsOnly && s.gatewayModels != nil
}

// offered are the models OpenRouter's catalog says are free among models. A free-only provider's stored list may
// still hold a paid one until its next sync (subscription.VendorModels); it is not offered, as the gateway does not
// serve it, as OmniRoute filters a free-only connection's models when it reads them
// (src/lib/db/models/freeOnlyAdmission.ts:62-76).
func (s *Server) offered(ctx context.Context, models []string) []string {
	out := make([]string, 0, len(models))

	for _, m := range models {
		if s.gatewayModels.OpenRouterFree(ctx, m) {
			out = append(out, m)
		}
	}

	return out
}

func providerOut(p profilestore.Provider) openapi.Provider {
	out := openapi.Provider{
		Name: p.Name, Kind: openapi.ProviderKind(p.Kind), BaseUrl: ptr(p.BaseURL), ApiKeyRef: ptr(p.APIKeyRef),
		Models: p.Models, HiddenModels: p.HiddenModels, Free: p.Free, Source: p.Source, UpdatedAt: p.UpdatedAt,
	}
	if p.Kind == profilestore.ProviderOpenRouter {
		freeOnly := p.FreeModelsOnly
		out.FreeModelsOnly = &freeOnly
	}
	if p.APIType != "" {
		t := openapi.ProviderApiType(p.APIType)
		out.ApiType = &t
	}
	if len(p.CustomHeaders) > 0 {
		headers := make(map[string]string, len(p.CustomHeaders))
		for k, v := range p.CustomHeaders {
			headers[k] = v
		}
		out.CustomHeaders = &headers
	}

	return out
}

// ListTools returns Hypomnema's tools by family (issue #536): the names and
// families a profile's or a Bot's tools and tools_off take.
func (s *Server) ListTools(context.Context, openapi.ListToolsRequestObject) (openapi.ListToolsResponseObject, error) {
	out := openapi.ListTools200JSONResponse{Data: make([]openapi.ToolFamily, 0, len(agenttool.ToolFamilies))}
	for _, f := range agenttool.ToolFamilies {
		out.Data = append(out.Data, openapi.ToolFamily{
			Name: f.Name, Description: f.Description, Pattern: f.Pattern, Tools: append([]string{}, f.Tools...),
		})
	}

	return out, nil
}
