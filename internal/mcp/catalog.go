package mcp

import (
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"unicode"

	"github.com/discohaus/discopanel/internal/rbac"
	optionsv1 "github.com/discohaus/discopanel/pkg/proto/discopanel/options/v1"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/protometa"
	web "github.com/discohaus/discopanel/web/discopanel"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"gopkg.in/yaml.v3"
)

// SafetyTier classifies the side-effect profile of an RPC operation.
type SafetyTier string

const (
	TierRead        SafetyTier = "read"
	TierWrite       SafetyTier = "write"
	TierDestructive SafetyTier = "destructive"
)

// Capability classifies which DiscoAI permission gates an operation.
type Capability string

const (
	CapabilityRead    Capability = "read"
	CapabilityWrite   Capability = "write"
	CapabilityExecute Capability = "execute"
)

// CapabilitySet controls which AI capabilities are enabled for an MCP session.
type CapabilitySet struct {
	Read    bool
	Write   bool
	Execute bool
}

// Allows reports whether cap is permitted by the set.
func (c CapabilitySet) Allows(cap Capability) bool {
	switch cap {
	case CapabilityRead:
		return c.Read
	case CapabilityWrite:
		return c.Write
	case CapabilityExecute:
		return c.Execute
	default:
		return false
	}
}

// Operation describes one unary discopanel.v1 ConnectRPC method.
type Operation struct {
	ID         string // Service.Method (e.g. ServerService.ListServers)
	Procedure  string // /discopanel.v1.ServerService/ListServers
	Service    string // ServerService
	Method     string // ListServers
	Summary    string
	Tier       SafetyTier
	Capability Capability
	Perm       *optionsv1.RpcPerm
	Input      protoreflect.MessageDescriptor
	Output     protoreflect.MessageDescriptor
}

// Hard denylist of identity, credential, role, and AI-configuration mutations blocked across both DiscoAI and /mcp.
var deniedProcedures = map[string]bool{
	"/discopanel.v1.AIService/UpdateAIConfig":       true,
	"/discopanel.v1.AIService/TestAIConnection":     true,
	"/discopanel.v1.AIService/ListAIModels":         true,
	"/discopanel.v1.AIService/ListConversations":    true,
	"/discopanel.v1.AIService/GetConversation":      true,
	"/discopanel.v1.AIService/DeleteConversation":   true,
	"/discopanel.v1.AIService/ClearConversations":   true,
	"/discopanel.v1.AuthService/Login":              true,
	"/discopanel.v1.AuthService/Logout":             true,
	"/discopanel.v1.AuthService/Register":           true,
	"/discopanel.v1.AuthService/ChangePassword":     true,
	"/discopanel.v1.AuthService/UpdateAuthSettings": true,
	"/discopanel.v1.AuthService/CreateInvite":       true,
	"/discopanel.v1.AuthService/DeleteInvite":       true,
	"/discopanel.v1.AuthService/CreateAPIToken":     true,
	"/discopanel.v1.AuthService/DeleteAPIToken":     true,
	"/discopanel.v1.AuthService/UseRecoveryKey":     true,
	"/discopanel.v1.UserService/CreateUser":         true,
	"/discopanel.v1.UserService/UpdateUser":         true,
	"/discopanel.v1.UserService/DeleteUser":         true,
	"/discopanel.v1.RoleService/CreateRole":         true,
	"/discopanel.v1.RoleService/UpdateRole":         true,
	"/discopanel.v1.RoleService/DeleteRole":         true,
	"/discopanel.v1.RoleService/UpdatePermissions":  true,
}

// Explicit overrides mapping live execution RPCs annotated with UPDATE to CapabilityExecute.
var executeOverrides = map[string]bool{
	"/discopanel.v1.TaskService/TriggerTask": true,
	"/discopanel.v1.ServerService/SendChat":  true,
}

// Explicit destructive overrides for non-DELETE actions that overwrite or destroy state.
var destructiveOverrides = map[string]bool{
	"/discopanel.v1.ServerService/RecreateServer":  true,
	"/discopanel.v1.ServerService/RestoreBackup":   true,
	"/discopanel.v1.ServerService/ClearServerLogs": true,
	"/discopanel.v1.ModuleService/RecreateModule":  true,
}

// IsDeniedProcedure reports whether a procedure is permanently blocked from MCP and DiscoAI invocation.
func IsDeniedProcedure(procedure string) bool {
	return deniedProcedures[strings.TrimSpace(procedure)]
}

// Explicit safety tier table for public and session RPCs without resource/action annotations.
var publicSessionTiers = map[string]SafetyTier{
	"/discopanel.v1.AuthService/GetAuthStatus":             TierRead,
	"/discopanel.v1.AuthService/GetOIDCLoginURL":           TierRead,
	"/discopanel.v1.AuthService/ValidateInvite":            TierRead,
	"/discopanel.v1.AuthService/GetCurrentUser":            TierRead,
	"/discopanel.v1.AuthService/ListAPITokens":             TierRead,
	"/discopanel.v1.AuthService/Login":                     TierWrite,
	"/discopanel.v1.AuthService/Logout":                    TierWrite,
	"/discopanel.v1.AuthService/Register":                  TierWrite,
	"/discopanel.v1.AuthService/ChangePassword":            TierWrite,
	"/discopanel.v1.AuthService/CreateAPIToken":            TierWrite,
	"/discopanel.v1.AuthService/DeleteAPIToken":            TierDestructive,
	"/discopanel.v1.AuthService/UseRecoveryKey":            TierDestructive,
	"/discopanel.v1.MinecraftService/GetMinecraftVersions": TierRead,
	"/discopanel.v1.MinecraftService/GetModLoaders":        TierRead,
	"/discopanel.v1.MinecraftService/GetDockerImages":      TierRead,
	"/discopanel.v1.SupportService/GetVersionStatus":       TierRead,
	"/discopanel.v1.AIService/GetAIStatus":                 TierRead,
}

// Catalog holds all discovered discopanel.v1 unary RPCs.
type Catalog struct {
	ops         []*Operation
	byID        map[string]*Operation
	byProcedure map[string]*Operation
}

// NewCatalog discovers all unary discopanel.v1 procedures from compiled protobuf descriptors.
func NewCatalog() (*Catalog, error) {
	summaries := loadOpenAPISummaries()

	c := &Catalog{
		byID:        make(map[string]*Operation),
		byProcedure: make(map[string]*Operation),
	}

	var classifyErr error
	protoregistry.GlobalFiles.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
		if fd.Package() != "discopanel.v1" {
			return true
		}
		svcs := fd.Services()
		for i := range svcs.Len() {
			sd := svcs.Get(i)
			methods := sd.Methods()
			for j := range methods.Len() {
				md := methods.Get(j)
				if md.IsStreamingClient() || md.IsStreamingServer() {
					continue
				}
				proc := fmt.Sprintf("/%s/%s", sd.FullName(), md.Name())
				if deniedProcedures[proc] {
					continue
				}
				perm := protometa.Perm(proc)
				tier, err := classifyProcedure(proc, perm)
				if err != nil {
					classifyErr = err
					return false
				}
				capKind := classifyCapability(proc, perm, tier)

				id := fmt.Sprintf("%s.%s", sd.Name(), md.Name())
				summary := summaries[proc]
				if summary == "" {
					summary = fallbackSummary(string(sd.Name()), string(md.Name()))
				}

				op := &Operation{
					ID:         id,
					Procedure:  proc,
					Service:    string(sd.Name()),
					Method:     string(md.Name()),
					Summary:    summary,
					Tier:       tier,
					Capability: capKind,
					Perm:       perm,
					Input:      md.Input(),
					Output:     md.Output(),
				}
				c.ops = append(c.ops, op)
				c.byID[id] = op
				c.byProcedure[proc] = op
			}
		}
		return true
	})

	if classifyErr != nil {
		return nil, classifyErr
	}

	sort.Slice(c.ops, func(i, j int) bool {
		return c.ops[i].ID < c.ops[j].ID
	})

	return c, nil
}

func classifyProcedure(procedure string, perm *optionsv1.RpcPerm) (SafetyTier, error) {
	if perm == nil {
		return "", fmt.Errorf("procedure %s has no RBAC permission annotation", procedure)
	}
	if perm.GetPublic() || perm.GetSession() {
		tier, ok := publicSessionTiers[procedure]
		if !ok {
			return "", fmt.Errorf("public/session procedure %s has no safety tier classification", procedure)
		}
		return tier, nil
	}
	if destructiveOverrides[procedure] {
		return TierDestructive, nil
	}
	switch perm.Action {
	case optionsv1.ActionType_ACTION_TYPE_READ:
		return TierRead, nil
	case optionsv1.ActionType_ACTION_TYPE_DELETE:
		return TierDestructive, nil
	case optionsv1.ActionType_ACTION_TYPE_CREATE,
		optionsv1.ActionType_ACTION_TYPE_UPDATE,
		optionsv1.ActionType_ACTION_TYPE_START,
		optionsv1.ActionType_ACTION_TYPE_STOP,
		optionsv1.ActionType_ACTION_TYPE_RESTART,
		optionsv1.ActionType_ACTION_TYPE_COMMAND,
		optionsv1.ActionType_ACTION_TYPE_WRITE,
		optionsv1.ActionType_ACTION_TYPE_EXECUTE:
		return TierWrite, nil
	default:
		return "", fmt.Errorf("procedure %s has unsupported action %v", procedure, perm.Action)
	}
}

func classifyCapability(procedure string, perm *optionsv1.RpcPerm, tier SafetyTier) Capability {
	if tier == TierRead {
		return CapabilityRead
	}
	if executeOverrides[procedure] {
		return CapabilityExecute
	}
	if perm != nil {
		switch perm.Action {
		case optionsv1.ActionType_ACTION_TYPE_START,
			optionsv1.ActionType_ACTION_TYPE_STOP,
			optionsv1.ActionType_ACTION_TYPE_RESTART,
			optionsv1.ActionType_ACTION_TYPE_COMMAND,
			optionsv1.ActionType_ACTION_TYPE_EXECUTE:
			return CapabilityExecute
		}
	}
	return CapabilityWrite
}

// Operations returns all cataloged operations in deterministic order.
func (c *Catalog) Operations() []*Operation {
	return c.ops
}

// Resolve looks up an operation by "Service.Method" or "/discopanel.v1.Service/Method".
func (c *Catalog) Resolve(name string) (*Operation, bool) {
	trimmed := strings.TrimSpace(name)
	if op, ok := c.byID[trimmed]; ok {
		return op, true
	}
	if op, ok := c.byProcedure[trimmed]; ok {
		return op, true
	}
	if !strings.HasPrefix(trimmed, "/") && strings.Contains(trimmed, "/") {
		if op, ok := c.byProcedure["/"+trimmed]; ok {
			return op, true
		}
	}
	return nil, false
}

// CanCall reports whether a caller's roles allow invoking op (ignoring object-specific grants when scoped).
func (c *Catalog) CanCall(enforcer *rbac.Enforcer, user *v1.User, op *Operation) bool {
	if op == nil || op.Perm == nil {
		return false
	}
	if op.Perm.GetPublic() {
		return true
	}
	if user == nil {
		return false
	}
	if op.Perm.GetSession() {
		return true
	}
	if enforcer == nil {
		return false
	}
	if op.Perm.ObjectIdField != "" || op.Perm.GetCollection() {
		allowed, err := enforcer.EnforceAny(user.Roles, op.Perm.Resource, op.Perm.Action)
		return err == nil && allowed
	}
	allowed, err := enforcer.Enforce(user.Roles, op.Perm.Resource, op.Perm.Action, "*")
	return err == nil && allowed
}

// CanCallProcedure checks caller permission for a procedure path.
func (c *Catalog) CanCallProcedure(enforcer *rbac.Enforcer, user *v1.User, procedure string) bool {
	op, ok := c.byProcedure[procedure]
	if !ok {
		return false
	}
	return c.CanCall(enforcer, user, op)
}

// HasPermittedTier reports whether the caller can invoke at least one operation in tier allowed by caps.
func (c *Catalog) HasPermittedTier(enforcer *rbac.Enforcer, user *v1.User, tier SafetyTier, caps CapabilitySet) bool {
	for _, op := range c.ops {
		if op.Tier == tier && caps.Allows(op.Capability) && c.CanCall(enforcer, user, op) {
			return true
		}
	}
	return false
}

// PermSummary formats the RBAC requirement of an operation for LLM consumption.
func PermSummary(perm *optionsv1.RpcPerm) string {
	if perm == nil {
		return "denied"
	}
	if perm.GetPublic() {
		return "public"
	}
	if perm.GetSession() {
		return "authenticated session"
	}
	base := fmt.Sprintf("%s:%s", protometa.Name(perm.Resource), protometa.Name(perm.Action))
	if perm.ObjectIdField != "" {
		return fmt.Sprintf("%s (scoped by %s)", base, perm.ObjectIdField)
	}
	if perm.GetCollection() {
		return base + " (filtered collection)"
	}
	return base
}

func fallbackSummary(service, method string) string {
	words := splitCamel(method)
	svc := strings.TrimSuffix(service, "Service")
	if len(words) == 0 {
		return method
	}
	return fmt.Sprintf("%s (%s)", strings.Join(words, " "), svc)
}

func splitCamel(s string) []string {
	var words []string
	var cur []rune
	runes := []rune(s)
	for i, r := range runes {
		if i > 0 && unicode.IsUpper(r) {
			prevUpper := unicode.IsUpper(runes[i-1])
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if !prevUpper || nextLower {
				words = append(words, string(cur))
				cur = nil
			}
		}
		cur = append(cur, r)
	}
	if len(cur) > 0 {
		words = append(words, string(cur))
	}
	return words
}

// Reads optional operation summaries from embedded schemav1.yaml when frontend assets exist.
func loadOpenAPISummaries() map[string]string {
	out := make(map[string]string)
	buildFS, err := web.BuildFS()
	if err != nil {
		return out
	}
	raw, err := fs.ReadFile(buildFS, "schemav1.yaml")
	if err != nil {
		return out
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Summary string `yaml:"summary"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return out
	}
	for path, methods := range doc.Paths {
		proc := "/" + strings.TrimPrefix(path, "/")
		if post, ok := methods["post"]; ok && post.Summary != "" {
			out[proc] = strings.TrimSpace(post.Summary)
		}
	}
	return out
}
