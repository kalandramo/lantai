CREATE SCHEMA IF NOT EXISTS cp;

CREATE TABLE cp.tenants (
  tenant_id   uuid PRIMARY KEY,
  name        text NOT NULL,
  status      text NOT NULL DEFAULT 'active',
  timezone    text NOT NULL DEFAULT 'Asia/Shanghai',
  created_at  timestamptz NOT NULL,
  CONSTRAINT ck_tenants_status CHECK (status IN ('active','suspended','deleted'))
);

CREATE TABLE cp.workspaces (
  tenant_id     uuid NOT NULL,
  workspace_id  uuid PRIMARY KEY,
  name          text NOT NULL,
  created_at    timestamptz NOT NULL,
  CONSTRAINT uq_workspaces_name UNIQUE (tenant_id, name)
);

CREATE TABLE cp.members (
  tenant_id    uuid NOT NULL,
  principal_id uuid NOT NULL,
  workspace_id uuid NOT NULL,
  role         text NOT NULL,
  created_at   timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, principal_id, workspace_id, role)
);

CREATE TABLE cp.flows (
  tenant_id     uuid NOT NULL,
  flow_id       uuid PRIMARY KEY,
  workspace_id  uuid NOT NULL,
  name          text NOT NULL,
  created_at    timestamptz NOT NULL,
  CONSTRAINT uq_flows_name UNIQUE (tenant_id, workspace_id, name)
);

CREATE TABLE cp.flow_versions (
  tenant_id     uuid NOT NULL,
  flow_id       uuid NOT NULL,
  version       bigint NOT NULL,
  definition    jsonb NOT NULL,
  content_hash  bytea NOT NULL,
  published_by  uuid NOT NULL,
  published_at  timestamptz NOT NULL,
  warnings      jsonb NOT NULL DEFAULT '[]'::jsonb,
  PRIMARY KEY (flow_id, version)
);

CREATE TABLE cp.agent_defs (
  tenant_id    uuid NOT NULL,
  agent_id     uuid PRIMARY KEY,
  workspace_id uuid NOT NULL,
  name         text NOT NULL,
  created_at   timestamptz NOT NULL,
  CONSTRAINT uq_agent_defs_name UNIQUE (tenant_id, workspace_id, name)
);

CREATE TABLE cp.agent_versions (
  tenant_id    uuid NOT NULL,
  agent_id     uuid NOT NULL,
  version      bigint NOT NULL,
  definition   jsonb NOT NULL,
  content_hash bytea NOT NULL,
  published_at timestamptz NOT NULL,
  PRIMARY KEY (agent_id, version)
);

CREATE TABLE cp.apps (
  tenant_id    uuid NOT NULL,
  app_id       uuid PRIMARY KEY,
  workspace_id uuid NOT NULL,
  name         text NOT NULL,
  created_at   timestamptz NOT NULL,
  CONSTRAINT uq_apps_name UNIQUE (tenant_id, workspace_id, name)
);

CREATE TABLE cp.triggers (
  tenant_id            uuid NOT NULL,
  trigger_id           uuid PRIMARY KEY,
  app_id               uuid NOT NULL,
  type                 text NOT NULL,
  flow_id              uuid NOT NULL,
  flow_version         bigint NOT NULL,
  canary_flow_version  bigint,
  canary_percent       int,
  config               jsonb NOT NULL,
  enabled              boolean NOT NULL DEFAULT false,
  CONSTRAINT ck_triggers_type CHECK (type IN
    ('channel.message','webhook','schedule','event','manual','subflow')),
  CONSTRAINT ck_triggers_canary CHECK (canary_percent IS NULL OR (canary_percent BETWEEN 1 AND 99))
);

CREATE TABLE cp.capabilities (
  name            text NOT NULL,
  version         int  NOT NULL,
  kind            text NOT NULL,
  manifest        jsonb NOT NULL,
  content_hash    bytea NOT NULL,
  registered_at   timestamptz NOT NULL,
  PRIMARY KEY (name, version),
  CONSTRAINT ck_cap_kind CHECK (kind IN ('invoke','event'))
);

CREATE TABLE cp.tenant_capabilities (
  tenant_id       uuid NOT NULL,
  name            text NOT NULL,
  version         int  NOT NULL,
  kind            text NOT NULL,
  manifest        jsonb NOT NULL,
  content_hash    bytea NOT NULL,
  registered_at   timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, name, version),
  CONSTRAINT ck_tenant_cap_kind CHECK (kind IN ('invoke','event'))
);

CREATE TABLE cp.connectors (
  tenant_id     uuid NOT NULL,
  connector_id  uuid PRIMARY KEY,
  workspace_id  uuid NOT NULL,
  type          text NOT NULL,
  config        jsonb NOT NULL,
  secret_ref    text,
  created_at    timestamptz NOT NULL
);

CREATE TABLE cp.plugin_installs (
  tenant_id      uuid NOT NULL,
  install_id     uuid PRIMARY KEY,
  workspace_id   uuid NOT NULL,
  package_ref    text NOT NULL,
  package_digest bytea NOT NULL,
  scan_status    text NOT NULL,
  state          text NOT NULL,
  installed_at   timestamptz NOT NULL,
  CONSTRAINT ck_pi_scan CHECK (scan_status IN ('pending','passed','failed')),
  CONSTRAINT ck_pi_state CHECK (state IN ('installed','active','draining','removed')),
  CONSTRAINT ck_pi_active_scanned CHECK (state <> 'active' OR scan_status = 'passed')
);

CREATE TABLE cp.secrets (
  tenant_id    uuid NOT NULL,
  secret_ref   text NOT NULL,
  backend      text NOT NULL,
  backend_path text NOT NULL,
  created_at   timestamptz NOT NULL,
  rotated_at   timestamptz,
  PRIMARY KEY (tenant_id, secret_ref)
);

CREATE TABLE cp.policies (
  tenant_id   uuid NOT NULL,
  policy_id   uuid NOT NULL,
  version     bigint NOT NULL,
  document    jsonb NOT NULL,
  created_by  uuid NOT NULL,
  created_at  timestamptz NOT NULL,
  PRIMARY KEY (policy_id, version)
);

CREATE TABLE cp.budgets (
  tenant_id           uuid NOT NULL,
  budget_id           uuid PRIMARY KEY,
  scope               text NOT NULL,
  scope_ref           uuid NOT NULL,
  period              text NOT NULL,
  max_cost_micro_cny  bigint NOT NULL,
  max_tokens          bigint NOT NULL,
  CONSTRAINT ck_budget_scope CHECK (scope IN ('tenant','workspace','flow')),
  CONSTRAINT ck_budget_period CHECK (period IN ('day','month'))
);

-- RLS：cp 下所有带 tenant_id 的表
ALTER TABLE cp.workspaces ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cp.workspaces USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE cp.members ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cp.members USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE cp.flows ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cp.flows USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE cp.flow_versions ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cp.flow_versions USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE cp.agent_defs ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cp.agent_defs USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE cp.agent_versions ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cp.agent_versions USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE cp.apps ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cp.apps USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE cp.triggers ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cp.triggers USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE cp.connectors ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cp.connectors USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE cp.plugin_installs ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cp.plugin_installs USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE cp.secrets ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cp.secrets USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE cp.policies ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cp.policies USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
ALTER TABLE cp.budgets ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cp.budgets USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);

ALTER TABLE cp.tenant_capabilities ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON cp.tenant_capabilities
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);