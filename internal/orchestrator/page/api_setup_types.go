package page

import "time"

type apiSetupResponse struct {
	Accounts        []apiGitHubAccount `json:"accounts"`
	AccountsProblem string             `json:"accountsProblem"`
	Defaults        apiGitHubDefaults  `json:"defaults"`
	Jira            apiJiraState       `json:"jira"`
	Teams           apiTeamsState      `json:"teams"`
	Repos           []apiRepoState     `json:"repos"`
	RepoCounts      apiRepoCounts      `json:"repoCounts"`
	Agent           apiAgentModelState `json:"agent"`
	Hydrator        apiHydratorState   `json:"hydrator"`
	Verifier        apiVerifierState   `json:"verifier"`
	Schedules       []apiScheduleState `json:"schedules"`
	Agy             apiAgyState        `json:"agy"`
	Problem         string             `json:"problem"`
	Notify          bool               `json:"notify"`
	Restart         bool               `json:"restart"`
	Now             time.Time          `json:"now"`
}

type apiGitHubAccount struct {
	ID             string    `json:"id"`
	AuthMode       string    `json:"authMode"`
	ModeLabel      string    `json:"modeLabel"`
	Owner          string    `json:"owner"`
	ClientID       string    `json:"clientId"`
	CommitAuthor   string    `json:"commitAuthor"`
	API            string    `json:"api"`
	Web            string    `json:"web"`
	ReviewBotsMode string    `json:"reviewBotsMode"`
	ReviewBots     string    `json:"reviewBots"`
	MaxRounds      string    `json:"maxRounds"`
	CapLabel       string    `json:"capLabel"`
	Login          string    `json:"login"`
	Health         string    `json:"health"`
	StatusLabel    string    `json:"statusLabel"`
	StatusClass    string    `json:"statusClass"`
	NotOwner       bool      `json:"notOwner"`
	Expired        bool      `json:"expired"`
	WrongTokenType bool      `json:"wrongTokenType"`
	HasRepoCache   bool      `json:"hasRepoCache"`
	Renews         time.Time `json:"renews"`
	Lasts          time.Time `json:"lasts"`
	BoundRepos     int       `json:"boundRepos"`
	Problem        string    `json:"problem"`
}

type apiGitHubDefaults struct {
	ReviewBots       string `json:"reviewBots"`
	MaxRounds        string `json:"maxRounds"`
	CapLabel         string `json:"capLabel"`
	DefaultMaxRounds int    `json:"defaultMaxRounds"`
	DefaultCapLabel  string `json:"defaultCapLabel"`
	Problem          string `json:"problem"`
}

type apiJiraProjectOption struct {
	Key      string `json:"key"`
	Name     string `json:"name"`
	Selected bool   `json:"selected"`
	Manual   bool   `json:"manual"`
}

type apiJiraState struct {
	Site           string                 `json:"site"`
	Email          string                 `json:"email"`
	CloudID        string                 `json:"cloudId"`
	Projects       string                 `json:"projects"`
	AddProjects    string                 `json:"addProjects"`
	ProjectOptions []apiJiraProjectOption `json:"projectOptions"`
	HasSelected    bool                   `json:"hasSelected"`
	Active         bool                   `json:"active"`
	Preview        bool                   `json:"preview"`
	PreviewID      string                 `json:"previewId"`
	HasToken       bool                   `json:"hasToken"`
	Off            bool                   `json:"off"`
}

type apiTeamsState struct {
	HasWebhook bool `json:"hasWebhook"`
	Off        bool `json:"off"`
}

type apiRepoCounts struct {
	Total        int `json:"total"`
	SetUp        int `json:"setUp"`
	Starred      int `json:"starred"`
	NeedsAccount int `json:"needsAccount"`
}

type apiRepoState struct {
	Order                 int             `json:"order"`
	Name                  string          `json:"name"`
	CloneURL              string          `json:"cloneUrl"`
	Base                  string          `json:"base"`
	Account               string          `json:"account"`
	AccountOwner          string          `json:"accountOwner"`
	FullName              string          `json:"fullName"`
	Ambiguous             bool            `json:"ambiguous"`
	NeedsAccount          bool            `json:"needsAccount"`
	SetUp                 bool            `json:"setUp"`
	OtherSetUp            bool            `json:"otherSetUp"`
	BaseSetUp             bool            `json:"baseSetUp"`
	Model                 string          `json:"model"`
	Limits                string          `json:"limits"`
	MaxCheckFixes         string          `json:"maxCheckFixes"`
	MinorThreshold        string          `json:"minorThreshold"`
	MaxTokens             string          `json:"maxTokens"`
	MaxDuration           string          `json:"maxDuration"`
	SpendTokens           string          `json:"spendTokens"`
	SpendReviews          string          `json:"spendReviews"`
	Checks                []string        `json:"checks"`
	Reviewers             []string        `json:"reviewers"`
	IgnoreChecks          []string        `json:"ignoreChecks"`
	Tickets               bool            `json:"tickets"`
	Sandboxed             bool            `json:"sandboxed"`
	ReviewProvider        string          `json:"reviewProvider"`
	CodeRabbitOff         bool            `json:"codeRabbitOff"`
	CodeRabbitDeepOff     bool            `json:"codeRabbitDeepOff"`
	CodeRabbitPROff       bool            `json:"codeRabbitPrOff"`
	CodeRabbitMinSeverity string          `json:"codeRabbitMinSeverity"`
	CodeRabbitVerify      bool            `json:"codeRabbitVerify"`
	CustomBase            bool            `json:"customBase"`
	Configured            bool            `json:"configured"`
	Starred               bool            `json:"starred"`
	Problem               string          `json:"problem"`
	SourcesLabel          string          `json:"sourcesLabel"`
	SourcesClass          string          `json:"sourcesClass"`
	IntakeSummary         string          `json:"intakeSummary"`
	CodeRabbitLabel       string          `json:"codeRabbitLabel"`
	CodeRabbitClass       string          `json:"codeRabbitClass"`
	ReviewLabel           string          `json:"reviewLabel"`
	ReviewClass           string          `json:"reviewClass"`
	UIVerify              apiRepoUIVerify `json:"uiVerify"`
}

type apiAgentModelState struct {
	Default         string `json:"default"`
	Route           string `json:"route"`
	Triage          string `json:"triage"`
	Plan            string `json:"plan"`
	Review          string `json:"review"`
	Hydrator        string `json:"hydrator"`
	Verify          string `json:"verify"`
	Builtin         string `json:"builtin"`
	BuiltinRoute    string `json:"builtinRoute"`
	BuiltinTriage   string `json:"builtinTriage"`
	BuiltinPlan     string `json:"builtinPlan"`
	BuiltinReview   string `json:"builtinReview"`
	BuiltinHydrator string `json:"builtinHydrator"`
	BuiltinVerify   string `json:"builtinVerify"`
	Rules           string `json:"rules"`
}

type apiHydratorMCPTool struct {
	ID           string `json:"id"`
	Spec         string `json:"spec"`
	Server       string `json:"server"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	ReadOnlyHint bool   `json:"readOnlyHint"`
	Enabled      bool   `json:"enabled"`
}

type apiHydratorMCPServer struct {
	Name              string               `json:"name"`
	Source            string               `json:"source"`
	Plugin            string               `json:"plugin"`
	Transport         string               `json:"transport"`
	Status            string               `json:"status"`
	Badge             string               `json:"badge"`
	Cached            bool                 `json:"cached"`
	NeedsAttention    bool                 `json:"needsAttention"`
	AttentionLabel    string               `json:"attentionLabel"`
	EnabledCount      int                  `json:"enabledCount"`
	TotalCount        int                  `json:"totalCount"`
	ReadTools         []apiHydratorMCPTool `json:"readTools"`
	WriteTools        []apiHydratorMCPTool `json:"writeTools"`
	WriteEnabledCount int                  `json:"writeEnabledCount"`
}

type apiHydratorMCPState struct {
	Synced          bool                   `json:"synced"`
	SyncedAt        time.Time              `json:"syncedAt"`
	EnabledCount    int                    `json:"enabledCount"`
	TotalTools      int                    `json:"totalTools"`
	StandaloneCount int                    `json:"standaloneCount"`
	PluginCount     int                    `json:"pluginCount"`
	StaleCacheDirs  int                    `json:"staleCacheDirs"`
	Warnings        []string               `json:"warnings"`
	Problem         string                 `json:"problem"`
	Servers         []apiHydratorMCPServer `json:"servers"`
	UnlistedEnabled []apiHydratorMCPTool   `json:"unlistedEnabled"`
}

type apiHydratorState struct {
	MaxFileMB      string              `json:"maxFileMb"`
	MaxTotalMB     string              `json:"maxTotalMb"`
	MaxFiles       string              `json:"maxFiles"`
	MaxTokens      string              `json:"maxTokens"`
	DefaultFileMB  int                 `json:"defaultFileMb"`
	DefaultTotalMB int                 `json:"defaultTotalMb"`
	DefaultFiles   int                 `json:"defaultFiles"`
	DefaultTokens  int64               `json:"defaultTokens"`
	MCP            apiHydratorMCPState `json:"mcp"`
}

type apiScheduleState struct {
	ID      string `json:"id"`
	Repo    string `json:"repo"`
	Title   string `json:"title"`
	Prompt  string `json:"prompt"`
	Cadence string `json:"cadence"`
	Day     string `json:"day"`
	At      string `json:"at"`
	When    string `json:"when"`
	PR      bool   `json:"pr"`
	Branch  string `json:"branch"`
	Off     bool   `json:"off"`
}

type apiAgyState struct {
	Settings string   `json:"settings"`
	Missing  []string `json:"missing"`
	Problem  string   `json:"problem"`
}

type apiLoginState struct {
	AccountID string    `json:"accountId"`
	Owner     string    `json:"owner"`
	Status    string    `json:"status"`
	Code      string    `json:"code"`
	URL       string    `json:"url"`
	Expires   time.Time `json:"expires"`
	Login     string    `json:"login"`
	Problem   string    `json:"problem"`
}

type apiAgyModel struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type apiFileView struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Title   string `json:"title"`
	Path    string `json:"path"`
	Content string `json:"content"`
}

type apiCheck struct {
	Status string `json:"status"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
	Fix    string `json:"fix"`
}

type apiAccountReq struct {
	ID             string `json:"id"`
	Account        string `json:"account"`
	AuthMode       string `json:"authMode"`
	ClientID       string `json:"clientId"`
	Owner          string `json:"owner"`
	CommitAuthor   string `json:"commitAuthor"`
	API            string `json:"api"`
	Web            string `json:"web"`
	ReviewBotsMode string `json:"reviewBotsMode"`
	ReviewBots     string `json:"reviewBots"`
	MaxRounds      string `json:"maxRounds"`
	CapLabel       string `json:"capLabel"`
	Token          string `json:"token"`
	Force          bool   `json:"force"`
	DeleteSecrets  bool   `json:"deleteSecrets"`
}

type apiDefaultsReq struct {
	ReviewBots string `json:"reviewBots"`
	MaxRounds  string `json:"maxRounds"`
	CapLabel   string `json:"capLabel"`
}

type apiRepoAccountReq struct {
	Repo    string `json:"repo"`
	Account string `json:"account"`
}

type apiToggleReq struct {
	On *bool `json:"on"`
}

type apiRepoToggleReq struct {
	Repo string `json:"repo"`
	On   *bool  `json:"on"`
}

type apiRepoReviewProviderReq struct {
	Repo     string `json:"repo"`
	Provider string `json:"provider"`
}

type apiRepoMinSeverityReq struct {
	Repo     string `json:"repo"`
	Severity string `json:"severity"`
}

type apiRepoNameReq struct {
	Repo string `json:"repo"`
}

type apiRepoReq struct {
	Repo           string  `json:"repo"`
	Account        *string `json:"account"`
	Base           string  `json:"base"`
	Model          string  `json:"model"`
	MaxCheckFixes  string  `json:"maxCheckFixes"`
	MinorThreshold string  `json:"minorThreshold"`
	MaxTokens      string  `json:"maxTokens"`
	MaxDuration    string  `json:"maxDuration"`
	SpendTokens    string  `json:"spendTokens"`
	SpendReviews   string  `json:"spendReviews"`
}

type apiJiraReq struct {
	Site          string   `json:"site"`
	Email         string   `json:"email"`
	Token         string   `json:"token"`
	Projects      []string `json:"projects"`
	AddProjects   string   `json:"addProjects"`
	RemoveProject string   `json:"removeProject"`
	CloudID       string   `json:"cloudId"`
	Preview       bool     `json:"preview"`
	PreviewID     string   `json:"previewId"`
	Save          bool     `json:"save"`
}

type apiTeamsReq struct {
	WebhookURL string `json:"webhookUrl"`
	Save       bool   `json:"save"`
}

type apiAgentModelReq struct {
	Default  string `json:"default"`
	Route    string `json:"route"`
	Triage   string `json:"triage"`
	Plan     string `json:"plan"`
	Review   string `json:"review"`
	Hydrator string `json:"hydrator"`
	Verify   string `json:"verify"`
	Rules    string `json:"rules"`
}

type apiHydratorReq struct {
	MaxFileMB  string `json:"maxFileMb"`
	MaxTotalMB string `json:"maxTotalMb"`
	MaxFiles   string `json:"maxFiles"`
	MaxTokens  string `json:"maxTokens"`
}

type apiHydratorMCPReq struct {
	Tools []string `json:"tools"`
}

type apiScheduleReq struct {
	ID      string `json:"id"`
	Repo    string `json:"repo"`
	Title   string `json:"title"`
	Prompt  string `json:"prompt"`
	Cadence string `json:"cadence"`
	Day     string `json:"day"`
	At      string `json:"at"`
	PR      bool   `json:"pr"`
	On      *bool  `json:"on"`
}

type apiEditFileReq struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Content string `json:"content"`
}
