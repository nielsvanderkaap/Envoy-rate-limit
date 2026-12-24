// LLM gateway on Azure: Envoy (with the rate limit server) and llm-access on Azure
// Container Apps, Azure Managed Redis for the counters, Azure Database for
// PostgreSQL for the configuration, and Microsoft Entra ID as the identity
// provider. Every Azure resource is an Azure Verified Module (AVM), except the
// Key Vault secret with the Redis key and the data collection rule for the access
// logs (AVM's module has no OTLP sources). Workloads use system-assigned managed
// identities only.
//
// Stages, run by deploy.sh:
//   deployApps=false  registry, Key Vault, Redis, PostgreSQL, Log Analytics (with
//                     the data collection endpoint and rule for the access logs),
//                     Container Apps environment, Entra apps (gateway, portal)
//   deployApps=true   the same, plus the Envoy, llm-access and portal container
//                     apps, the db-init job and their role assignments; needs the images in
//                     the registry (imageTag). New apps first go through a
//                     bootstrap deployment (see "Applications" below).
targetScope = 'resourceGroup'

// ---------------------------------------------------------------------------
// Parameters
// ---------------------------------------------------------------------------

@description('Short environment name used in resource names, for example dev or prod. Lowercase letters and digits.')
@minLength(2)
@maxLength(8)
param environmentName string

@description('Prefix of the resource names. Lowercase letters and digits.')
@minLength(2)
@maxLength(6)
param namePrefix string = 'llmgw'

@description('Region of all resources.')
param location string = resourceGroup().location

@description('Tags for all resources.')
param tags object = {}

@description('Deploy the container apps and the db-init job. Needs the images in the registry.')
param deployApps bool = false

@description('Tag of the llm-envoy, llm-access, llm-portal and db-init images in the registry.')
param imageTag string = 'latest'

@description('Deploy the portal (portal/): its app registration and container app. Users manage their own API keys there; administrators manage models, client applications and limits.')
param deployPortal bool = true

@description('Comma-separated apps to deploy with a public placeholder image, so their system-assigned identities exist and get their roles before the real image is pulled: any of envoy, llm-access, portal, db-init. deploy.sh sets it for apps that don\'t exist yet.')
param bootstrap string = ''

@description('OpenTelemetry Collector image (repository:tag) in the registry; deploy.sh imports it. Only used with otlpAccessLogs.')
param otelCollectorImage string = 'otel/opentelemetry-collector-contrib:0.167.0'

// Microsoft Entra ID -----------------------------------------------------------

@description('Client ID of an existing app registration for the gateway. Empty: create one (needs permission to create app registrations).')
param entraApiAppId string = ''

@description('Application ID URI of the existing app registration (entraApiAppId), if it has one.')
param entraApiIdentifierUri string = ''

@description('Display name of the app registration that is created when entraApiAppId is empty.')
param entraAppDisplayName string = 'LLM gateway (${environmentName})'

@description('Only callers assigned to the gateway app registration can get a token for it.')
param entraAppRoleAssignmentRequired bool = false

@description('Client ID of an existing app registration for the portal (a single-page application with the redirect URIs <portal URL>/callback and /signed-out). Empty: create one.')
param entraPortalAppId string = ''

@description('Display name of the portal\'s app registration that is created when entraPortalAppId is empty.')
param entraPortalAppDisplayName string = 'LLM gateway portal (${environmentName})'

@description('Extra Microsoft Entra administrators of PostgreSQL, for example a group of operators: [{ objectId, principalName, principalType: Group|User|ServicePrincipal }]. They can manage the configuration tables.')
param postgresEntraAdmins array = []

// Test client applications --------------------------------------------------------

@description('Create two test client applications with admin consent for Gateway.Access (modules/entra-test-clients.bicep): agentic development, with the self-service group agentic-developers, and an Open WebUI chatbot. db-init registers them with limits for testClientModels. The deploying user must be allowed to grant tenant-wide consent and create groups.')
param deployTestClients bool = false

@description('Models of the test client applications, as <provider>/<model> from llmProviders; others are left out.')
param testClientModels object = {
  agentic: ['primary/gpt-5.4', 'primary/gpt-5.4-mini']
  openWebUi: ['primary/gpt-5.4-mini']
}

@description('Open WebUI\'s base URL, for its redirect URI <url>/oauth/oidc/callback.')
param openWebUiUrl string = 'http://localhost:3000'

@description('Object IDs of users or groups to add to agentic-developers, comma-separated.')
param agenticDeveloperIds string = ''

// LLM backend: model providers -----------------------------------------------------

@description('The model providers. Each model gets its own Microsoft Foundry resource (so its own API key) with one deployment named after the model. Clients call /v1/<provider>/<model>/...; Envoy\'s routes for them are in envoy/envoy.azure.yaml, which must list the same models.')
@minLength(1)
param llmProviders llmProviderType[] = [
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

@description('Region of the Foundry resources; the models must be available there.')
param foundryLocation string = location

type llmProviderType = {
  @description('Provider name: lower-case letters, digits and "-". In the path (/v1/<provider>/...), resource and secret names, and the name of its Envoy file (envoy/envoy.azure.yaml).')
  name: string
  @description('The provider\'s models.')
  @minLength(1)
  models: foundryModelType[]
}

type foundryModelType = {
  @description('Model name, also the deployment name in Foundry.')
  name: string
  @description('Model version.')
  version: string
  @description('Deployment type, for example GlobalStandard, DataZoneStandard or Standard.')
  skuName: string
  @description('Thousands of tokens per minute.')
  capacity: int
}

// llm-access ------------------------------------------------------------------

@description('How long identities, API keys and limits are cached (ACCESS_CACHE_TTL).')
param cacheTtl string = '30s'

// Sizing ----------------------------------------------------------------------

@description('Region of PostgreSQL. Some regions don\'t accept new flexible servers for every subscription (the error then lists no versions); check with: az postgres flexible-server list-skus --location <region>.')
param postgresLocation string = location

@description('PostgreSQL compute size.')
param postgresSkuName string = 'Standard_B1ms'

@description('PostgreSQL tier; must match postgresSkuName.')
@allowed(['Burstable', 'GeneralPurpose', 'MemoryOptimized'])
param postgresTier string = 'Burstable'

@description('PostgreSQL major version.')
param postgresVersion string = '17'

@description('PostgreSQL storage in GB.')
param postgresStorageSizeGB int = 32

@description('Azure Managed Redis SKU, for example Balanced_B0 (0.5 GB), Balanced_B1 (1 GB) or MemoryOptimized_M10.')
param redisSkuName string = 'Balanced_B0'

@description('Azure Managed Redis high availability (a replica, and the SLA). Without it the counters are lost when the node restarts, which resets the month\'s budgets.')
param redisHighAvailability bool = true

@description('Envoy replicas.')
param envoyMinReplicas int = 1
param envoyMaxReplicas int = 5

@description('llm-access replicas.')
param llmAccessMinReplicas int = 1
param llmAccessMaxReplicas int = 5

@description('Portal replicas. 0: scales to zero when nobody uses it (the first request then waits a few seconds).')
param portalMinReplicas int = 0
param portalMaxReplicas int = 2

@description('Key Vault purge protection. A purge-protected vault blocks its name for 90 days after deletion; without it, a deleted vault can be purged (az keyvault purge). Can\'t be turned off on a vault that has it.')
param keyVaultPurgeProtection bool = false

@description('Days of logs kept in Log Analytics.')
param logRetentionDays int = 30

// Access logs (OpenTelemetry) --------------------------------------------------

@description('Send the access logs over OTLP to Azure Monitor: a data collection endpoint and rule write them to the Log Analytics workspace, and the OpenTelemetry Collector runs as a sidecar of Envoy. false: Envoy writes them to stdout, for the Container Apps console log.')
param otlpAccessLogs bool = true

// ---------------------------------------------------------------------------
// Names
// ---------------------------------------------------------------------------

var suffix = uniqueString(subscription().id, resourceGroup().id, environmentName)
var base = '${namePrefix}-${environmentName}'
var names = {
  logAnalytics: 'log-${base}'
  dataCollectionEndpoint: 'dce-${base}'
  dataCollectionRule: 'dcr-${base}-otlp'
  registry: take('cr${namePrefix}${environmentName}${suffix}', 50)
  keyVault: take('kv-${base}-${take(suffix, 6)}', 24) // at most 24 characters
  redis: 'amr-${base}-${take(suffix, 6)}'
  postgres: 'psql-${base}-${take(suffix, 6)}'
  environment: 'cae-${base}'
  envoyApp: 'ca-${base}-envoy'
  llmAccessApp: 'ca-${base}-llm-access'
  portalApp: 'ca-${base}-portal'
  dbInitJob: 'caj-${base}-db-init'
  entraApp: '${base}-${suffix}'
  entraPortalApp: '${base}-portal-${suffix}'
  entraTestClients: '${base}-test-${suffix}'
}

var databaseName = 'access'
var redisKeySecretName = 'redis-primary-key'
var useAzureMonitor = otlpAccessLogs

// Every model of every provider. One Foundry resource per model, so that every model
// has its own API key.
//   id: <provider>-<model name in lower case, "." and "_" as "-">, for example
//       secondary-gpt-5-4-mini: in resource and secret names. In upper case with "_"
//       (SECONDARY_GPT_5_4_MINI), in the names of the API key variable and of the
//       host name placeholder in envoy/envoy.azure.yaml.
var providerModels = flatten(map(llmProviders, p => map(p.models, m => {
  ...m
  provider: p.name
  id: '${p.name}-${replace(replace(toLower(m.name), '.', '-'), '_', '-')}'
})))
// The models as llm-access names them (<provider>/<model>): db-init registers them.
var gatewayModels = map(providerModels, m => { id: '${m.provider}/${m.name}', description: '${m.name} (${m.provider})' })
var gatewayModelIds = map(gatewayModels, m => m.id)
var llmModels = map(providerModels, m => {
  ...m
  account: 'ais-${base}-${m.id}-${take(suffix, 6)}' // also its subdomain: globally unique
  host: 'ais-${base}-${m.id}-${take(suffix, 6)}.openai.azure.com'
  keySecret: 'llm-key-${m.id}' // Key Vault and Container Apps secret with the API key
  keyEnv: 'LLM_KEY_${toUpper(replace(m.id, '-', '_'))}' // Envoy reads the key from this variable
  hostPlaceholder: 'HOST_${toUpper(replace(m.id, '-', '_'))}' // in envoy/envoy.azure.yaml
})

// ---------------------------------------------------------------------------
// Monitoring
// ---------------------------------------------------------------------------

module logAnalytics 'br/public:avm/res/operational-insights/workspace:0.16.2' = {
  name: 'logAnalytics'
  params: {
    name: names.logAnalytics
    location: location
    tags: tags
    dataRetention: logRetentionDays
  }
}

// Access logs over OTLP (otlpAccessLogs), with Azure Monitor's native OTLP
// ingestion: the collector sends OTLP/HTTP to the data collection endpoint (DCE),
// and the data collection rule (DCR) writes the records to the workspace. No keys:
// the collector signs in with Envoy's system-assigned identity, which gets
// Monitoring Metrics Publisher on the DCR (otlpPublisher).
module dataCollectionEndpoint 'br/public:avm/res/insights/data-collection-endpoint:0.5.1' = if (useAzureMonitor) {
  name: 'dataCollectionEndpoint'
  params: {
    name: names.dataCollectionEndpoint
    location: location
    tags: tags
    publicNetworkAccess: 'Enabled' // the collector has no private network path
  }
}

// For the DCE's logs ingestion host, which the module doesn't output.
resource dataCollectionEndpointRef 'Microsoft.Insights/dataCollectionEndpoints@2024-03-11' existing = if (useAzureMonitor) {
  name: names.dataCollectionEndpoint
  dependsOn: [dataCollectionEndpoint]
}

// Not AVM: avm/res/insights/data-collection-rule has no directDataSources, the
// sources for data sent straight to the DCE. Logs only, after Microsoft's template
// (https://github.com/microsoft/AzureMonitorCommunity, Azure Services/Azure
// Monitor/OpenTelemetry/OTLP_DCE_DCR_ARM_Template.txt) without its Application
// Insights reference and the Azure Monitor workspace, which only metrics need.
resource otlpDataCollectionRule 'Microsoft.Insights/dataCollectionRules@2024-03-11' = if (useAzureMonitor) {
  name: names.dataCollectionRule
  location: location
  tags: tags
  properties: {
    description: 'Envoy access logs, sent over OTLP by the OpenTelemetry Collector'
    dataCollectionEndpointId: dataCollectionEndpoint!.outputs.resourceId
    directDataSources: {
      otelLogs: [
        {
          name: 'otelLogs'
          streams: ['Microsoft-OTel-Logs']
          enrichWithResourceAttributes: ['*'] // service.name as a column
        }
      ]
    }
    destinations: {
      logAnalytics: [{ name: 'workspace', workspaceResourceId: logAnalytics.outputs.resourceId }]
    }
    dataFlows: [{ streams: ['Microsoft-OTel-Logs'], destinations: ['workspace'] }]
  }
}

// The collector's logs URL (AZURE_MONITOR_LOGS_ENDPOINT in otel-collector/azure.yaml).
// The stream in the URL is Microsoft-OTLP-Logs, as Microsoft documents it.
var otlpLogsEndpoint = useAzureMonitor
  ? '${dataCollectionEndpointRef!.properties.logsIngestion.endpoint}/datacollectionRules/${otlpDataCollectionRule!.properties.immutableId}/streams/Microsoft-OTLP-Logs/otlp/v1/logs'
  : ''

// ---------------------------------------------------------------------------
// Microsoft Entra ID: the gateway's and the portal's app registrations
// ---------------------------------------------------------------------------

// The portal's URL is known before its app exists: Container Apps names an app's
// host <app name>.<environment default domain>. Its redirect URIs need it.
var portalUrl = 'https://${names.portalApp}.${containerAppsEnvironment.outputs.defaultDomain}'

// Clients of the gateway, the portal included, get its scope only through an
// administrator's consent: nothing is pre-authorized.
module entraApp 'modules/entra-app.bicep' = if (empty(entraApiAppId)) {
  name: 'entraApp'
  params: {
    uniqueName: names.entraApp
    displayName: entraAppDisplayName
    appRoleAssignmentRequired: entraAppRoleAssignmentRequired
  }
}

var apiAppId = empty(entraApiAppId) ? entraApp!.outputs.appId : entraApiAppId

module entraPortalApp 'modules/entra-portal-app.bicep' = if (deployPortal && empty(entraPortalAppId)) {
  name: 'entraPortalApp'
  params: {
    uniqueName: names.entraPortalApp
    displayName: entraPortalAppDisplayName
    portalUrl: portalUrl
    // Declares Gateway.Access, so an administrator's consent on the portal covers
    // it. With an existing gateway app the scope's ID isn't known: add it by hand.
    gatewayAppId: apiAppId
    gatewayScopeId: empty(entraApiAppId) ? entraApp!.outputs.scopeId : ''
  }
}

var portalAppId = !deployPortal ? '' : empty(entraPortalAppId) ? entraPortalApp!.outputs.appId : entraPortalAppId

// Test client applications, consented to Gateway.Access by this deployment.
module entraTestClients 'modules/entra-test-clients.bicep' = if (deployTestClients) {
  name: 'entraTestClients'
  params: {
    environmentName: environmentName
    uniqueNamePrefix: names.entraTestClients
    gatewayAppId: apiAppId
    gatewayScopeId: empty(entraApiAppId) ? entraApp!.outputs.scopeId : ''
    openWebUiUrl: openWebUiUrl
    agenticDeveloperIds: filter(map(split(agenticDeveloperIds, ','), id => trim(id)), id => !empty(id))
  }
}

// Client applications db-init registers when they aren't yet, with limits for their
// models (only models in llmProviders; tokens per calendar month).
var seedClients = !deployTestClients
  ? []
  : [
      {
        id: entraTestClients!.outputs.agenticAppId
        name: 'Agentic development (test)'
        self_service_group: entraTestClients!.outputs.agenticDevelopersGroupId
        models: filter(testClientModels.agentic, m => contains(gatewayModelIds, m))
        bucket_tokens: 2000000 // each developer
        client_tokens: 20000000 // all of them together
      }
      {
        id: entraTestClients!.outputs.openWebUiAppId
        name: 'Open WebUI (test)'
        self_service_group: null
        models: filter(testClientModels.openWebUi, m => contains(gatewayModelIds, m))
        bucket_tokens: 200000
        client_tokens: 5000000
      }
    ]

var apiIdentifierUri = empty(entraApiAppId) ? entraApp!.outputs.identifierUri : entraApiIdentifierUri
// Scopes of the gateway's API: <application ID URI, or the app ID>/<scope>. An
// existing app registration (entraApiAppId) must have the delegated scope Gateway.Access.
var apiScopePrefix = empty(apiIdentifierUri) ? apiAppId : apiIdentifierUri
var apiUserScope = '${apiScopePrefix}/${empty(entraApiAppId) ? entraApp!.outputs.scope : 'Gateway.Access'}'

// ---------------------------------------------------------------------------
// Container registry and Key Vault
// ---------------------------------------------------------------------------

module registry 'br/public:avm/res/container-registry/registry:0.13.3' = {
  name: 'registry'
  params: {
    name: names.registry
    location: location
    tags: tags
    acrSku: 'Basic'
    acrAdminUserEnabled: false
    // No publicNetworkAccess: Basic is always public, and with it set the module adds
    // a network rule set (default action Deny), which Basic doesn't support.
    zoneRedundancy: 'Disabled'
  }
}

// Secrets for Envoy: the Redis access key (redisKeySecret below) and the models'
// API keys (exported by the Foundry modules). Public endpoint; access through Azure RBAC.
module keyVault 'br/public:avm/res/key-vault/vault:0.15.0' = {
  name: 'keyVault'
  params: {
    name: names.keyVault
    location: location
    tags: tags
    sku: 'standard'
    enableRbacAuthorization: true
    enablePurgeProtection: keyVaultPurgeProtection
    enableVaultForDeployment: false
    enableVaultForDiskEncryption: false
    enableVaultForTemplateDeployment: false
    publicNetworkAccess: 'Enabled'
    networkAcls: { bypass: 'AzureServices', defaultAction: 'Allow' }
  }
}

// ---------------------------------------------------------------------------
// Azure Managed Redis: the rate limit counters
// ---------------------------------------------------------------------------

// The rate limit server signs in with the access key (it has no Entra support),
// over TLS on port 10000. Enterprise clustering gives one endpoint that behaves
// like a single Redis server (REDIS_TYPE=single). The key goes to Key Vault, not
// into the template outputs.
module redis 'br/public:avm/res/cache/redis-enterprise:0.6.0' = {
  name: 'redis'
  params: {
    name: names.redis
    location: location
    tags: tags
    skuName: redisSkuName
    highAvailability: redisHighAvailability ? 'Enabled' : 'Disabled'
    minimumTlsVersion: '1.2'
    publicNetworkAccess: 'Enabled'
    database: {
      clusteringPolicy: 'EnterpriseCluster'
      clientProtocol: 'Encrypted'
      port: 10000
      accessKeysAuthentication: 'Enabled'
    }
  }
}

// The module has no Key Vault export: read the database's key here and store it.
resource redisDatabase 'Microsoft.Cache/redisEnterprise/databases@2025-07-01' existing = {
  name: '${names.redis}/default'
}

resource keyVaultResource 'Microsoft.KeyVault/vaults@2024-11-01' existing = {
  name: names.keyVault
}

resource redisKeySecret 'Microsoft.KeyVault/vaults/secrets@2024-11-01' = {
  parent: keyVaultResource
  name: redisKeySecretName
  properties: {
    value: redisDatabase.listKeys().primaryKey
  }
  dependsOn: [keyVault, redis]
}

// ---------------------------------------------------------------------------
// Azure Database for PostgreSQL: the configuration
// ---------------------------------------------------------------------------

// Microsoft Entra authentication only: no passwords. The db-init job's system-
// assigned identity is an Entra administrator (from the second stage on, once the
// job exists); it creates the database and llm-access's role.
module postgres 'br/public:avm/res/db-for-postgre-sql/flexible-server:0.16.2' = {
  name: 'postgres'
  params: {
    name: names.postgres
    location: postgresLocation
    tags: tags
    skuName: postgresSkuName
    tier: postgresTier
    version: postgresVersion
    storageSizeGB: postgresStorageSizeGB
    availabilityZone: -1
    highAvailability: 'Disabled'
    geoRedundantBackup: 'Disabled'
    authConfig: {
      activeDirectoryAuth: 'Enabled'
      passwordAuth: 'Disabled'
      tenantId: tenant().tenantId
    }
    administrators: concat(
      deployApps
        ? [
            {
              objectId: dbInitJob!.outputs.systemAssignedMIPrincipalId!
              principalName: names.dbInitJob // a system-assigned identity is named after its resource
              principalType: 'ServicePrincipal'
            }
          ]
        : [],
      postgresEntraAdmins
    )
    publicNetworkAccess: 'Enabled'
    // Container Apps (Consumption) has no fixed outbound IPs: allow connections from
    // Azure. Signing in still needs an Entra token of an administrator or role.
    firewallRules: [
      { name: 'AllowAllAzureServicesAndResourcesWithinAzureIps', startIpAddress: '0.0.0.0', endIpAddress: '0.0.0.0' }
    ]
  }
}

// ---------------------------------------------------------------------------
// Microsoft Foundry: the LLM backend
// ---------------------------------------------------------------------------

// One Foundry resource (Azure AI Services with project management) per model, with one deployment named after the model. Each has its
// own API keys: the module writes key 1 to Key Vault (llm-key-<id>), and Envoy
// sends it in the api-key header on that model's route.
module foundry 'br/public:avm/res/cognitive-services/account:0.19.3' = [
  for m in llmModels: {
    name: 'foundry-${m.id}'
    params: {
      name: m.account
      location: foundryLocation
      tags: tags
      kind: 'AIServices'
      sku: 'S0'
      customSubDomainName: m.account
      allowProjectManagement: true
      disableLocalAuth: false // API keys: one per model
      publicNetworkAccess: 'Enabled'
      networkAcls: { defaultAction: 'Allow', bypass: 'AzureServices' }
      secretsExportConfiguration: {
        keyVaultResourceId: keyVault.outputs.resourceId
        accessKey1Name: m.keySecret
      }
      deployments: [
        {
          name: m.name
          model: { format: 'OpenAI', name: m.name, version: m.version }
          sku: { name: m.skuName, capacity: m.capacity }
          versionUpgradeOption: 'NoAutoUpgrade'
        }
      ]
    }
  }
]

// ---------------------------------------------------------------------------
// Container Apps environment
// ---------------------------------------------------------------------------

module containerAppsEnvironment 'br/public:avm/res/app/managed-environment:0.17.1' = {
  name: 'containerAppsEnvironment'
  params: {
    name: names.environment
    location: location
    tags: tags
    internal: false // Envoy has a public endpoint
    publicNetworkAccess: 'Enabled'
    zoneRedundant: false // zone redundancy needs a virtual network
    workloadProfiles: [{ name: 'Consumption', workloadProfileType: 'Consumption' }]
    appLogsConfiguration: {
      destination: 'log-analytics'
      logAnalyticsWorkspaceResourceId: logAnalytics.outputs.resourceId
    }
  }
}

// ---------------------------------------------------------------------------
// Applications (deployApps=true)
// ---------------------------------------------------------------------------
//
// Every app and the job has a system-assigned identity only. Such an identity
// exists once its app does, but the app needs AcrPull (and Envoy Key Vault access)
// to start. So the first deployment of an app (bootstrap) uses a public placeholder
// image without registry or Key Vault, the role assignments below follow, and the
// next deployment switches to the real image. deploy.sh does both.

var bootstrapApps = split(bootstrap, ',')
var bootstrapEnvoy = contains(bootstrapApps, 'envoy')
var bootstrapLlmAccess = contains(bootstrapApps, 'llm-access')
var bootstrapDbInit = contains(bootstrapApps, 'db-init')
var bootstrapPortal = contains(bootstrapApps, 'portal')
var placeholderImage = 'mcr.microsoft.com/k8se/quickstart:latest' // listens on port 80
var placeholderJobImage = 'mcr.microsoft.com/k8se/quickstart-jobs:latest'

var registryServer = registry.outputs.loginServer
// Built from the name, not taken from the module: the server's Entra administrator
// (the db-init job) needs it, so the server is deployed after the job. Public cloud.
var postgresFqdn = '${names.postgres}.postgres.database.azure.com'

// llm-access: ext_authz (gRPC 9001) and the API key endpoints (HTTP 8080). Only
// reachable inside the environment, over TCP ingress, so Envoy talks to it directly.
// Other apps reach an internal TCP app by its app name and exposed port
// (ca-...-llm-access:9001), not by its .internal. FQDN: that name goes to the
// environment's HTTP ingress, where a TCP connection on 9001 never completes.
module llmAccessApp 'br/public:avm/res/app/container-app:0.23.1' = if (deployApps) {
  name: 'llmAccessApp'
  params: {
    name: names.llmAccessApp
    location: location
    tags: tags
    environmentResourceId: containerAppsEnvironment.outputs.resourceId
    workloadProfileName: 'Consumption'
    managedIdentities: { systemAssigned: true }
    registries: bootstrapLlmAccess ? [] : [{ server: registryServer, identity: 'system' }]
    ingressExternal: false
    ingressTransport: 'tcp'
    ingressTargetPort: bootstrapLlmAccess ? 80 : 9001
    exposedPort: 9001
    ingressAllowInsecure: false
    additionalPortMappings: [{ external: false, targetPort: 8080, exposedPort: 8080 }]
    scaleSettings: { minReplicas: llmAccessMinReplicas, maxReplicas: llmAccessMaxReplicas }
    containers: [
      bootstrapLlmAccess
        ? { name: 'llm-access', image: placeholderImage, resources: { cpu: json('0.5'), memory: '1Gi' } }
        : {
            name: 'llm-access'
            image: '${registryServer}/llm-access:${imageTag}'
            resources: { cpu: json('0.5'), memory: '1Gi' }
            env: [
              // No password: signs in with an Entra token for its system-assigned
              // identity, whose PostgreSQL role is named after the app (db-init).
              {
                name: 'ACCESS_DATABASE_URL'
                value: 'postgres://${names.llmAccessApp}@${postgresFqdn}:5432/${databaseName}?sslmode=verify-full'
              }
              { name: 'ACCESS_DATABASE_ENTRA_AUTH', value: 'true' }
              // Entra v2.0 tokens carry the client in azp (v1.0: appid).
              { name: 'ACCESS_AUTH_CLIENT_ID_CLAIMS', value: 'azp,appid' }
              { name: 'ACCESS_CACHE_TTL', value: cacheTtl }
            ]
          }
    ]
  }
}

// Envoy's configuration: envoy/envoy.azure.yaml with the __PLACEHOLDERS__ filled in.
var loginEndpoint = environment().authentication.loginEndpoint // https://login.microsoftonline.com/
var loginHost = replace(replace(loginEndpoint, 'https://', ''), '/', '')
var jwtAudiences = join(map(filter([apiAppId, apiIdentifierUri], a => !empty(a)), a => '"${a}"'), ', ')

var envoyPlaceholders = {
  JWT_ISSUER: '${loginEndpoint}${tenant().tenantId}/v2.0'
  JWT_AUDIENCES: jwtAudiences
  JWKS_URI: '${loginEndpoint}${tenant().tenantId}/discovery/v2.0/keys'
  JWKS_HOST: loginHost
  LLM_ACCESS_HOST: names.llmAccessApp // the app name, not the FQDN: see llmAccessApp
  // Which access logger writes (sampling in percent): the JSON line on stdout for
  // Log Analytics, or OTLP to the collector, which only runs with useAzureMonitor.
  STDOUT_ACCESS_LOG_PERCENT: useAzureMonitor ? '0' : '100'
  OTLP_ACCESS_LOG_PERCENT: useAzureMonitor ? '100' : '0'
}
var envoyConfig = reduce(
  // and the Foundry host name of every model: __HOST_<PROVIDER>_<MODEL>__
  items(union(envoyPlaceholders, toObject(llmModels, m => m.hostPlaceholder, m => m.host))),
  loadTextContent('../envoy/envoy.azure.yaml'),
  (config, p) => replace(config, '__${p.key}__', p.value)
)

// The collector's configuration; it only runs with useAzureMonitor.
var otelAccessLogConfig = useAzureMonitor ? loadTextContent('../otel-collector/access-log.yaml') : ''
var otelExporterConfig = useAzureMonitor ? loadTextContent('../otel-collector/azure.yaml') : ''

// Envoy + rate limit server (one container). With useAzureMonitor, also the
// OpenTelemetry Collector as a sidecar that sends the access logs to Azure Monitor;
// otherwise Envoy writes them to stdout, and Container Apps sends them to Log
// Analytics. Public HTTPS ingress; TLS ends at the ingress. The system-assigned
// identity pulls the images, reads the Key Vault secrets and, in the collector
// (otel-collector/azure.yaml), sends to Azure Monitor.
module envoyApp 'br/public:avm/res/app/container-app:0.23.1' = if (deployApps) {
  name: 'envoyApp'
  // The Redis and models' keys must be in Key Vault, and llm-access should exist
  // (Envoy names it by its app name, so Bicep doesn't infer the dependency).
  dependsOn: [foundry, redisKeySecret, llmAccessApp]
  params: {
    name: names.envoyApp
    location: location
    tags: tags
    environmentResourceId: containerAppsEnvironment.outputs.resourceId
    workloadProfileName: 'Consumption'
    managedIdentities: { systemAssigned: true }
    registries: bootstrapEnvoy ? [] : [{ server: registryServer, identity: 'system' }]
    ingressExternal: true
    ingressTransport: 'http'
    ingressTargetPort: bootstrapEnvoy ? 80 : 10000
    ingressAllowInsecure: false
    scaleSettings: { minReplicas: envoyMinReplicas, maxReplicas: envoyMaxReplicas }
    secrets: bootstrapEnvoy
      ? []
      : concat(
          [
            { name: 'envoy-config', value: envoyConfig }
            { name: 'redis-key', keyVaultUrl: '${keyVault.outputs.uri}secrets/${redisKeySecretName}', identity: 'System' }
          ],
          useAzureMonitor
            ? [
                { name: 'otel-access-log', value: otelAccessLogConfig }
                { name: 'otel-exporter', value: otelExporterConfig }
              ]
            : [],
          // The models' API keys, written to Key Vault by the Foundry modules.
          map(llmModels, m => {
            name: m.keySecret
            keyVaultUrl: '${keyVault.outputs.uri}secrets/${m.keySecret}'
            identity: 'System'
          })
        )
    volumes: bootstrapEnvoy
      ? []
      : concat(
          [
            {
              name: 'envoy-config-volume' // not the secret's name: Container Apps makes a volume per secret too
              storageType: 'Secret'
              secrets: [{ secretRef: 'envoy-config', path: 'envoy.yaml' }]
            }
          ],
          useAzureMonitor
            ? [
                {
                  name: 'otel-config-volume'
                  storageType: 'Secret'
                  secrets: [
                    { secretRef: 'otel-access-log', path: 'access-log.yaml' }
                    { secretRef: 'otel-exporter', path: 'exporter.yaml' }
                  ]
                }
              ]
            : []
        )
    containers: bootstrapEnvoy
      ? [{ name: 'envoy', image: placeholderImage, resources: { cpu: json('0.5'), memory: '1Gi' } }]
      : concat(
          [
            {
              name: 'envoy'
              image: '${registryServer}/llm-envoy:${imageTag}'
              args: ['envoy', '-c', '/etc/envoy-azure/envoy.yaml']
              resources: { cpu: json('0.5'), memory: '1Gi' }
              env: concat(
                [
                  // Rate limit server (envoyproxy/ratelimit); fixed settings in envoy/Dockerfile.
                  { name: 'REDIS_URL', value: '${redis.outputs.hostName}:10000' }
                  { name: 'REDIS_TLS', value: 'true' }
                  { name: 'REDIS_AUTH', secretRef: 'redis-key' }
                  { name: 'LOG_LEVEL', value: 'warn' }
                  // Secret volumes don't start a new revision: this does, when the configuration changes.
                  { name: 'CONFIG_HASH', value: uniqueString(envoyConfig, otelAccessLogConfig, otelExporterConfig) }
                ],
                // The models' API keys, read by the routes (%ENVIRONMENT(LLM_KEY_...)%).
                map(llmModels, m => { name: m.keyEnv, secretRef: m.keySecret })
              )
              volumeMounts: [{ volumeName: 'envoy-config-volume', mountPath: '/etc/envoy-azure' }]
            }
          ],
          useAzureMonitor
            ? [
                {
                  name: 'otel-collector'
                  image: '${registryServer}/${otelCollectorImage}'
                  args: ['--config=/etc/otelcol/access-log.yaml', '--config=/etc/otelcol/exporter.yaml']
                  resources: { cpu: json('0.25'), memory: '0.5Gi' }
                  env: [{ name: 'AZURE_MONITOR_LOGS_ENDPOINT', value: otlpLogsEndpoint }]
                  volumeMounts: [{ volumeName: 'otel-config-volume', mountPath: '/etc/otelcol' }]
                }
              ]
            : []
        )
  }
}

// The portal (portal/): the React app in nginx, which also proxies the management
// API (/v1/me, /v1/admin/) to Envoy's public HTTPS endpoint, with
// certificate verification. Public HTTPS ingress. It holds no secrets: users sign in
// with Entra ID as a public client, and the system-assigned identity only pulls the
// image. Settings: portal/nginx/16-portal-config.envsh.
module portalApp 'br/public:avm/res/app/container-app:0.23.1' = if (deployApps && deployPortal) {
  name: 'portalApp'
  params: {
    name: names.portalApp
    location: location
    tags: tags
    environmentResourceId: containerAppsEnvironment.outputs.resourceId
    workloadProfileName: 'Consumption'
    managedIdentities: { systemAssigned: true }
    registries: bootstrapPortal ? [] : [{ server: registryServer, identity: 'system' }]
    ingressExternal: true
    ingressTransport: 'http'
    ingressTargetPort: bootstrapPortal ? 80 : 8080
    ingressAllowInsecure: false
    scaleSettings: { minReplicas: portalMinReplicas, maxReplicas: portalMaxReplicas }
    containers: [
      bootstrapPortal
        ? { name: 'portal', image: placeholderImage, resources: { cpu: json('0.25'), memory: '0.5Gi' } }
        : {
            name: 'portal'
            image: '${registryServer}/llm-portal:${imageTag}'
            resources: { cpu: json('0.25'), memory: '0.5Gi' }
            env: [
              { name: 'PORTAL_OIDC_AUTHORITY', value: '${loginEndpoint}${tenant().tenantId}/v2.0' }
              { name: 'PORTAL_OIDC_CLIENT_ID', value: portalAppId }
              // No offline_access: the portal uses no refresh tokens. The gateway's
              // scope makes the access token's audience the gateway.
              { name: 'PORTAL_OIDC_SCOPE', value: 'openid profile ${apiUserScope}' }
              { name: 'PORTAL_API_UPSTREAM', value: 'https://${envoyApp!.outputs.fqdn}' }
            ]
            probes: [
              { type: 'Liveness', httpGet: { path: '/healthz', port: 8080 }, periodSeconds: 30 }
              { type: 'Readiness', httpGet: { path: '/healthz', port: 8080 }, periodSeconds: 10 }
            ]
          }
    ]
  }
}

// db-init: a manually started job that runs the init scripts (db-init/init.d):
// creates the database and llm-access's Entra role, applies the migrations and
// grants. deploy.sh starts it after every deployment; it is safe to run again.
module dbInitJob 'br/public:avm/res/app/job:0.7.2' = if (deployApps) {
  name: 'dbInitJob'
  params: {
    name: names.dbInitJob
    location: location
    tags: tags
    environmentResourceId: containerAppsEnvironment.outputs.resourceId
    workloadProfileName: 'Consumption'
    triggerType: 'Manual'
    manualTriggerConfig: { parallelism: 1, replicaCompletionCount: 1 }
    replicaTimeout: 600
    replicaRetryLimit: 1
    managedIdentities: { systemAssigned: true }
    registries: bootstrapDbInit ? [] : [{ server: registryServer, identity: 'system' }]
    containers: [
      {
        name: 'db-init'
        image: bootstrapDbInit ? placeholderJobImage : '${registryServer}/db-init:${imageTag}'
        resources: { cpu: '0.25', memory: '0.5Gi' }
        env: concat([
          { name: 'PGHOST', value: postgresFqdn }
          { name: 'PGPORT', value: '5432' }
          { name: 'PGUSER', value: names.dbInitJob } // its Entra administrator role
          { name: 'PGSSLMODE', value: 'verify-full' }
          { name: 'PGSSLROOTCERT', value: 'system' }
          { name: 'APP_DATABASE', value: databaseName }
          { name: 'APP_ROLE', value: names.llmAccessApp }
          { name: 'APP_ROLE_OBJECT_ID', value: llmAccessApp!.outputs.systemAssignedMIPrincipalId! }
          { name: 'APP_ROLE_TYPE', value: 'service' }
          // Registers the models in llmProviders, and the test client applications.
          { name: 'SEED_MODELS', value: string(gatewayModels) }
          { name: 'SEED_CLIENTS', value: string(seedClients) }
        ], deployPortal ? [
          // Registers the portal as a client application (no self-service group).
          { name: 'PORTAL_CLIENT_ID', value: portalAppId }
        ] : [])
      }
    ]
  }
}

// ---------------------------------------------------------------------------
// Role assignments for the system-assigned identities
// ---------------------------------------------------------------------------

var roleIds = {
  acrPull: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '7f951dda-4ed3-4680-a7ca-43fe172d538d')
  keyVaultSecretsUser: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '4633458b-17de-408a-b874-0445c86b69e6')
  monitoringMetricsPublisher: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '3913510d-42f4-4e42-8a64-420c390055eb')
}

module envoyAcrPull 'br/public:avm/ptn/authorization/resource-role-assignment:0.1.2' = if (deployApps) {
  name: 'envoyAcrPull'
  params: {
    resourceId: registry.outputs.resourceId
    principalId: envoyApp!.outputs.systemAssignedMIPrincipalId!
    principalType: 'ServicePrincipal'
    roleName: 'AcrPull'
    roleDefinitionId: roleIds.acrPull
  }
}

module envoyKeyVaultSecrets 'br/public:avm/ptn/authorization/resource-role-assignment:0.1.2' = if (deployApps) {
  name: 'envoyKeyVaultSecrets'
  params: {
    resourceId: keyVault.outputs.resourceId
    principalId: envoyApp!.outputs.systemAssignedMIPrincipalId!
    principalType: 'ServicePrincipal'
    roleName: 'Key Vault Secrets User'
    roleDefinitionId: roleIds.keyVaultSecretsUser
  }
}

module llmAccessAcrPull 'br/public:avm/ptn/authorization/resource-role-assignment:0.1.2' = if (deployApps) {
  name: 'llmAccessAcrPull'
  params: {
    resourceId: registry.outputs.resourceId
    principalId: llmAccessApp!.outputs.systemAssignedMIPrincipalId!
    principalType: 'ServicePrincipal'
    roleName: 'AcrPull'
    roleDefinitionId: roleIds.acrPull
  }
}

module dbInitAcrPull 'br/public:avm/ptn/authorization/resource-role-assignment:0.1.2' = if (deployApps) {
  name: 'dbInitAcrPull'
  params: {
    resourceId: registry.outputs.resourceId
    principalId: dbInitJob!.outputs.systemAssignedMIPrincipalId!
    principalType: 'ServicePrincipal'
    roleName: 'AcrPull'
    roleDefinitionId: roleIds.acrPull
  }
}

module portalAcrPull 'br/public:avm/ptn/authorization/resource-role-assignment:0.1.2' = if (deployApps && deployPortal) {
  name: 'portalAcrPull'
  params: {
    resourceId: registry.outputs.resourceId
    principalId: portalApp!.outputs.systemAssignedMIPrincipalId!
    principalType: 'ServicePrincipal'
    roleName: 'AcrPull'
    roleDefinitionId: roleIds.acrPull
  }
}

// The collector sends the access logs to the data collection rule.
module otlpPublisher 'br/public:avm/ptn/authorization/resource-role-assignment:0.1.2' = if (deployApps && useAzureMonitor) {
  name: 'otlpPublisher'
  params: {
    resourceId: otlpDataCollectionRule.id
    principalId: envoyApp!.outputs.systemAssignedMIPrincipalId!
    principalType: 'ServicePrincipal'
    roleName: 'Monitoring Metrics Publisher'
    roleDefinitionId: roleIds.monitoringMetricsPublisher
  }
}

// ---------------------------------------------------------------------------
// Outputs
// ---------------------------------------------------------------------------

@description('Base URL of the gateway.')
output gatewayUrl string = deployApps ? 'https://${envoyApp!.outputs.fqdn}' : ''

@description('Client ID of the gateway\'s app registration: the audience of the access tokens.')
output entraApiAppId string = apiAppId

@description('Scope for the client credentials flow.')
output entraApiScope string = '${apiScopePrefix}/.default'

@description('Delegated scope for users: client apps request it to call the gateway on a user\'s behalf.')
output entraApiUserScope string = apiUserScope

@description('URL of the portal; empty without deployPortal.')
output portalUrl string = deployPortal ? portalUrl : ''

@description('Client ID of the portal\'s app registration: its client application in the gateway; empty without deployPortal.')
output entraPortalAppId string = portalAppId

@description('Application ID of the agentic development test client; empty without deployTestClients.')
output testAgenticAppId string = deployTestClients ? entraTestClients!.outputs.agenticAppId : ''

@description('Application ID of the Open WebUI test client; empty without deployTestClients.')
output testOpenWebUiAppId string = deployTestClients ? entraTestClients!.outputs.openWebUiAppId : ''

@description('Object ID of the group agentic-developers; empty without deployTestClients.')
output agenticDevelopersGroupId string = deployTestClients ? entraTestClients!.outputs.agenticDevelopersGroupId : ''

@description('Name of the portal\'s container app; empty without deployPortal.')
output portalAppName string = deployPortal ? names.portalApp : ''

@description('Token endpoint of the tenant.')
output entraTokenEndpoint string = '${loginEndpoint}${tenant().tenantId}/oauth2/v2.0/token'

output registryName string = registry.outputs.name
output registryLoginServer string = registryServer
output envoyAppName string = names.envoyApp
output llmAccessAppName string = names.llmAccessApp
output dbInitJobName string = names.dbInitJob

@description('OpenTelemetry Collector image for deploy.sh to import; empty without otlpAccessLogs.')
output otelCollectorImage string = useAzureMonitor ? otelCollectorImage : ''

@description('Resource ID of the data collection rule for the access logs; empty without otlpAccessLogs.')
output otlpDataCollectionRuleId string = useAzureMonitor ? otlpDataCollectionRule.id : ''
output postgresServerName string = postgres.outputs.name
output postgresFqdn string = postgresFqdn

@description('The models: their path on the gateway, provider, deployment and Foundry resource.')
output llmModels array = map(llmModels, m => {
  path: '/v1/${m.provider}/${m.name}/'
  provider: m.provider
  deployment: m.name
  foundryName: m.account
})
