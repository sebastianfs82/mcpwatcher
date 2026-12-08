package metamcp

// The types mirror the zod schemas of MetaMCP (packages/zod-types). A field
// that is nullable on the server is a pointer here.

// Server is McpServerSchema.
type Server struct {
	UUID        string            `json:"uuid"`
	Name        string            `json:"name"`
	Description *string           `json:"description"`
	Type        string            `json:"type"`
	Command     *string           `json:"command"`
	Args        []string          `json:"args"`
	Env         map[string]string `json:"env"`
	URL         *string           `json:"url"`
	BearerToken *string           `json:"bearerToken"`
	Headers     map[string]string `json:"headers"`
	UserID      *string           `json:"user_id"`
}

// ServerInput is CreateMcpServerRequestSchema / UpdateMcpServerRequestSchema.
//
// A nil pointer is omitted, which MetaMCP reads as "leave unchanged" on update.
// UserID is the exception: it carries three states (see Public), so it is set
// through the request body builder rather than a struct tag.
type ServerInput struct {
	Name        string            `json:"name"`
	Description *string           `json:"description,omitempty"`
	Type        string            `json:"type"`
	Command     *string           `json:"command,omitempty"`
	Args        []string          `json:"args,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	URL         *string           `json:"url,omitempty"`
	BearerToken *string           `json:"bearerToken,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`

	// Owner selects user_id: OwnerKeep omits it, OwnerPublic sends null and
	// any other value is sent as the owning user's id.
	Owner string `json:"-"`
}

// Owner values for ServerInput.Owner.
const (
	OwnerKeep   = ""
	OwnerPublic = "\x00public"
)

// Namespace is NamespaceSchema; Servers is only filled by namespaces.get.
type Namespace struct {
	UUID        string            `json:"uuid"`
	Name        string            `json:"name"`
	Description *string           `json:"description"`
	UserID      *string           `json:"user_id"`
	Servers     []NamespaceServer `json:"servers,omitempty"`
}

// NamespaceServer is NamespaceServerSchema: a server plus its status in the
// namespace.
type NamespaceServer struct {
	Server
	Status string `json:"status"`
}

// Server status values within a namespace.
const (
	StatusActive   = "ACTIVE"
	StatusInactive = "INACTIVE"
)

// NamespaceTool is NamespaceToolSchema, reduced to the fields needed to carry
// tool overrides across a namespace update.
type NamespaceTool struct {
	UUID                string  `json:"uuid"`
	Name                string  `json:"name"`
	ServerUUID          string  `json:"serverUuid"`
	OverrideName        *string `json:"overrideName"`
	OverrideTitle       *string `json:"overrideTitle"`
	OverrideDescription *string `json:"overrideDescription"`
	OverrideAnnotations any     `json:"overrideAnnotations"`
}

// HasOverrides reports whether any override is set on the tool.
func (t NamespaceTool) HasOverrides() bool {
	return t.OverrideName != nil || t.OverrideTitle != nil ||
		t.OverrideDescription != nil || t.OverrideAnnotations != nil
}
