using 'main.bicep'

// Values that differ per environment or are secret come from environment
// variables, so this file can be committed. deploy.sh sets DEPLOY_APPS and IMAGE_TAG.

param environmentName = readEnvironmentVariable('LLMGW_ENV', 'dev')

// Stage, bootstrap and images (set by deploy.sh).
param deployApps = bool(readEnvironmentVariable('DEPLOY_APPS', 'false'))
param bootstrap = readEnvironmentVariable('BOOTSTRAP', '')
param imageTag = readEnvironmentVariable('IMAGE_TAG', 'latest')

// LLM backend, for example Azure OpenAI: host myresource.openai.azure.com, header
// api-key. The credential is stored in Key Vault.
param llmBackendHost = readEnvironmentVariable('LLM_BACKEND_HOST')
param upstreamAuthHeaderName = readEnvironmentVariable('UPSTREAM_AUTH_HEADER', '')
param upstreamAuthValue = readEnvironmentVariable('UPSTREAM_AUTH_VALUE', '')

// Microsoft Entra ID. Leave entraApiAppId empty to create the app registration.
param entraApiAppId = readEnvironmentVariable('ENTRA_API_APP_ID', '')
param entraAppRoleAssignmentRequired = false

// Operators who manage the configuration tables, for example:
// [{ objectId: '<group object ID>', principalName: 'llm-gateway-operators', principalType: 'Group' }]
param postgresEntraAdmins = []

// Access logs to Azure Monitor (optional; see infra/README.md).
param otlpLogsEndpoint = readEnvironmentVariable('OTLP_LOGS_ENDPOINT', '')
param otlpDataCollectionRuleResourceId = readEnvironmentVariable('OTLP_DCR_RESOURCE_ID', '')

param tags = {
  workload: 'llm-gateway'
  environment: readEnvironmentVariable('LLMGW_ENV', 'dev')
}
