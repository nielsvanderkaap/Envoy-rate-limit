using 'main.bicep'

// Values that differ per environment or are secret come from environment
// variables, so this file can be committed. deploy.sh sets DEPLOY_APPS and IMAGE_TAG.

param environmentName = readEnvironmentVariable('LLMGW_ENV', 'dev')

// Stage, bootstrap and images (set by deploy.sh).
param deployApps = bool(readEnvironmentVariable('DEPLOY_APPS', 'false'))
param bootstrap = readEnvironmentVariable('BOOTSTRAP', '')
param imageTag = readEnvironmentVariable('IMAGE_TAG', 'latest')

// The model providers. A provider is a backend with its own models; clients call
// /v1/<provider>/<model>/..., for example /v1/secondary/gpt-5.4-mini/chat/completions.
// Each model gets its own Microsoft Foundry resource and API key, with a deployment
// named after the model. Envoy's routes are in envoy/envoy.azure.yaml: keep
// its models the same as here. Check the versions and your quota in the region:
// https://learn.microsoft.com/azure/foundry/openai/concepts/model-retirements
param llmProviders = [
  {
    name: 'primary'
    models: [
      { name: 'gpt-5.4', version: '2026-03-05', skuName: 'GlobalStandard', capacity: 10 }
      { name: 'gpt-5.4-mini', version: '2026-03-17', skuName: 'GlobalStandard', capacity: 10 }
      { name: 'gpt-5.4-nano', version: '2026-03-17', skuName: 'GlobalStandard', capacity: 10 }
    ]
  }
  {
    name: 'secondary'
    models: [
      { name: 'gpt-5.4-mini', version: '2026-03-17', skuName: 'GlobalStandard', capacity: 10 }
    ]
  }
]

// Microsoft Entra ID. Leave entraApiAppId empty to create the app registration.
param entraApiAppId = readEnvironmentVariable('ENTRA_API_APP_ID', '')
param entraAppRoleAssignmentRequired = false

// The portal (portal/). DEPLOY_PORTAL=false leaves it out. Leave entraPortalAppId
// empty to create its app registration.
param deployPortal = bool(readEnvironmentVariable('DEPLOY_PORTAL', 'true'))
param entraPortalAppId = readEnvironmentVariable('ENTRA_PORTAL_APP_ID', '')

// Operators who manage the configuration tables, for example:
// [{ objectId: '<group object ID>', principalName: 'llm-gateway-operators', principalType: 'Group' }]
param postgresEntraAdmins = []

// Access logs over OTLP to Azure Monitor, through a data collection rule (see
// infra/README.md, "Access logs"). OTLP_ACCESS_LOGS=false: to stdout instead.
param otlpAccessLogs = bool(readEnvironmentVariable('OTLP_ACCESS_LOGS', 'true'))

param tags = {
  workload: 'llm-gateway'
  environment: readEnvironmentVariable('LLMGW_ENV', 'dev')
}
