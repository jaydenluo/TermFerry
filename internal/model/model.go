// Package model 定义核心领域模型：密钥、服务器、绑定关系、审计日志。
package model

import "time"

// Algorithm 表示密钥算法类型。
type Algorithm string

const (
	AlgoED25519 Algorithm = "ed25519"
	AlgoRSA     Algorithm = "rsa"
	AlgoECDSA   Algorithm = "ecdsa"
)

// Key 是一把 SSH 密钥的台账记录。
//
// 安全约束：私钥只记录路径，绝不复制、绝不导出到数据库。
// PrivateKeyPath 为空表示该密钥是"外部已有密钥"，由用户自行保管。
type Key struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Algorithm 密钥算法
	Algorithm Algorithm `json:"algorithm"`
	// PrivateKeyPath 私钥在本机的绝对路径（只引用，不复制）
	PrivateKeyPath string `json:"privateKeyPath"`
	// PublicKey 公钥内容（ssh-ed25519 AAAA... comment）
	PublicKey string `json:"publicKey"`
	// Fingerprint SHA256 指纹，形如 SHA256:xxxx
	Fingerprint string `json:"fingerprint"`
	// HasPassphrase 该私钥是否带口令（需要通过 ssh-agent 解锁）
	HasPassphrase bool `json:"hasPassphrase"`
	// Options 写入 authorized_keys 时的前置选项（如 from=、no-port-forwarding）。
	// 用来限制这把密钥的使用范围与能力。
	Options   string    `json:"options"`
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"createdAt"`
	// Managed 是否由本工具生成（false 表示用户导入的已有密钥）
	Managed bool `json:"managed"`
}

// ConnectionSettings 保存 SSH 连接配置。凭据只保存引用。
type ConnectionSettings struct {
	AuthMode           string   `json:"authMode"`
	KeyID              string   `json:"keyId"`
	PrivateKeyPath     string   `json:"privateKeyPath,omitempty"`
	CredentialServerID string   `json:"credentialServerId"`
	TimeoutMS          int      `json:"timeoutMs"`
	HeartbeatMS        *int     `json:"heartbeatMs"`
	DefaultPath        string   `json:"defaultPath"`
	StartupScript      string   `json:"startupScript"`
	JumpIDs            []string `json:"jumpIds"`
	ProxyDisabled      bool     `json:"proxyDisabled"`
	ProxyURL           string   `json:"proxyUrl"`
	ProxyAuth          bool     `json:"proxyAuth,omitempty"`
}

// Server 是一台被纳管的服务器。
type Server struct {
	// ExpiryDate 是续费到期的日历日期，格式 YYYY-MM-DD。
	ExpiryDate string             `json:"expiryDate"`
	Connection ConnectionSettings `json:"connection"`
	ID         string             `json:"id"`
	// Alias 别名，之后可直接 ssh 别名 登录
	Alias string `json:"alias"`
	// Host IP 或域名
	Host string `json:"host"`
	// Port SSH 端口
	Port int `json:"port"`
	// User 登录用户名
	User string `json:"user"`
	// Group 分组 / 标签
	Group string `json:"group"`
	// PasswordLoginDisabled 表示"我们期望密码登录处于关闭状态"（用户/本工具的意图）。
	// 它不是探测到的瞬时状态 —— 实际状态见 PasswordAuthState。
	// 告警"密码登录被重新打开"的判定依赖这个标记，因此只有在用户显式
	// 执行"开启密码登录"时才应重置为 false。
	PasswordLoginDisabled bool `json:"passwordLoginDisabled"`
	// PasswordAuthState 由体检探测出的服务端实际状态：enabled / disabled / unknown
	PasswordAuthState string `json:"passwordAuthState"`
	// LastVerifiedAt 最近一次验证登录成功的时间
	LastVerifiedAt *time.Time `json:"lastVerifiedAt"`
	// LastCheckAt 最近一次体检时间
	LastCheckAt *time.Time `json:"lastCheckAt"`
	// LastCheckStatus 最近一次体检结果：ok / key_failed / password_reopened / unknown
	LastCheckStatus string `json:"lastCheckStatus"`
	// LastCheckMessage 最近一次体检的补充说明
	LastCheckMessage string `json:"lastCheckMessage"`
	// HostKeyFingerprint 记录的主机密钥指纹（TOFU 信任）
	HostKeyFingerprint string    `json:"hostKeyFingerprint"`
	Note               string    `json:"note"`
	CreatedAt          time.Time `json:"createdAt"`
	UpdatedAt          time.Time `json:"updatedAt"`
}

// Binding 表示服务器与密钥的绑定关系。
// SSH 本身允许一个账号挂多把公钥，因此是多对多；
// 但每台服务器有且仅有一把 Primary=true 的主密钥，用于日常登录。
type Binding struct {
	ID       string `json:"id"`
	ServerID string `json:"serverId"`
	KeyID    string `json:"keyId"`
	Primary  bool   `json:"primary"`
	// InstalledAt 公钥写入 authorized_keys 的时间
	InstalledAt time.Time `json:"installedAt"`
	// VerifiedAt 该绑定最后一次验证可用的时间
	VerifiedAt *time.Time `json:"verifiedAt"`
	// Note 备注
	Note string `json:"note"`
}

// ServerWithKeys 是前端列表用的聚合视图。
type ServerWithKeys struct {
	Server
	// Keys 该服务器上挂载的全部密钥
	Keys []Key `json:"keys"`
	// PrimaryKeyID 主密钥 ID
	PrimaryKeyID string `json:"primaryKeyId"`
	// PrimaryFingerprint 主密钥指纹前 8 位（列表展示用）
	PrimaryFingerprint string `json:"primaryFingerprint"`
}

// ActionType 审计动作类型。
type ActionType string

const (
	ActionAddServer     ActionType = "add_server"
	ActionDeleteServer  ActionType = "delete_server"
	ActionUpdateServer  ActionType = "update_server"
	ActionProvision     ActionType = "provision"
	ActionRotate        ActionType = "rotate"
	ActionHealthCheck   ActionType = "health_check"
	ActionDisablePass   ActionType = "disable_password"
	ActionEnablePass    ActionType = "enable_password"
	ActionCreateKey     ActionType = "create_key"
	ActionDeleteKey     ActionType = "delete_key"
	ActionTestKey       ActionType = "test_key"
	ActionImportServers ActionType = "import_servers"
	ActionExportConfig  ActionType = "export_config"
	ActionBatch         ActionType = "batch"
	ActionToolCall      ActionType = "tool_call"
	ActionToolResult    ActionType = "tool_result"
	ActionToolGrant     ActionType = "tool_grant"
	ActionToolApproval  ActionType = "tool_approval"
	ActionModelRequest  ActionType = "model_request"
)

// ResultType 审计结果类型。
type ResultType string

const (
	ResultSuccess  ResultType = "success"
	ResultFailure  ResultType = "failure"
	ResultSkipped  ResultType = "skipped"
	ResultDenied   ResultType = "denied"
	ResultCanceled ResultType = "canceled"
	ResultAllowed  ResultType = "allowed"
)

// AuditLog 是一条审计记录。
type AuditLog struct {
	ID         int64      `json:"id"`
	Time       time.Time  `json:"time"`
	ServerID   string     `json:"serverId"`
	ServerName string     `json:"serverName"`
	Action     ActionType `json:"action"`
	Result     ResultType `json:"result"`
	Message    string     `json:"message"`
	Detail     string     `json:"detail"`
}

// LogLevel 日志级别。
type LogLevel string

const (
	LevelInfo    LogLevel = "info"
	LevelSuccess LogLevel = "success"
	LevelWarn    LogLevel = "warn"
	LevelError   LogLevel = "error"
	LevelStep    LogLevel = "step"
)

// LogEntry 是执行日志流中的一条记录。
type LogEntry struct {
	ID       int64     `json:"id"`
	Time     time.Time `json:"time"`
	TaskID   string    `json:"taskId"`
	ServerID string    `json:"serverId"`
	Server   string    `json:"server"`
	Level    LogLevel  `json:"level"`
	Message  string    `json:"message"`
}

// TaskState 批量任务状态。
type TaskState string

const (
	TaskPending   TaskState = "pending"
	TaskRunning   TaskState = "running"
	TaskSuccess   TaskState = "success"
	TaskFailed    TaskState = "failed"
	TaskCancelled TaskState = "cancelled"
)

// Task 是一个批量执行任务的进度视图。
type Task struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"`
	State     TaskState  `json:"state"`
	Total     int        `json:"total"`
	Completed int        `json:"completed"`
	Failed    int        `json:"failed"`
	StartedAt time.Time  `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt"`
	Summary   string     `json:"summary"`
}
