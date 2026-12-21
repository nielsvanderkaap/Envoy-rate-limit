// LLM gateway on Azure: Envoy (with the rate limit server) and llm-access on Azure
// Container Apps, Azure Cache for Redis (Basic) for the counters, Azure Database
// for PostgreSQL for the configuration, and Microsoft Entra ID as the identity
// provider. Every Azure resource is an Azure Verified Module (AVM). Workloads use
// system-assigned managed identities only.
//
// Stages, run by deploy.sh:
//   deployApps=false  network, registry, Key Vault, Redis, PostgreSQL, Log
//                     Analytics, Container Apps environment, Entra app
//   deployApps=true   the same, plus the Envoy and llm-access container apps, the
//                     db-init job and their role assignments; needs the images in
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

@description('Tag of the llm-envoy, llm-access and db-init images in the registry.')
param imageTag string = 'latest'

@description('Comma-separated apps to deploy with a public placeholder image, so their system-assigned identities exist and get their roles before the real image is pulled: any of envoy, llm-access, db-init. deploy.sh sets it for apps that don\'t exist yet.')
param bootstrap string = ''

@description('OpenTelemetry Collector image (repository:tag) in the registry; deploy.sh imports it.')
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

@description('Extra Microsoft Entra administrators of PostgreSQL, for example a group of operators: [{ objectId, principalName, principalType: Group|User|ServicePrincipal }]. They can manage the configuration tables.')
param postgresEntraAdmins array = []

// LLM backend -----------------------------------------------------------------

@description('Host name of the LLM backend, for example myresource.openai.azure.com.')
param llmBackendHost string

@description('Port of the LLM backend.')
param llmBackendPort int = 443

@description('Connect to the LLM backend with TLS (certificate and host name checked).')
param llmBackendTls bool = true

@description('Header that carries the backend credential, for example api-key or authorization. Empty: no credential is added.')
param upstreamAuthHeaderName string = ''

@description('Value of that header, for example the API key or "Bearer <key>". Stored in Key Vault.')
@secure()
param upstreamAuthValue string = ''

// llm-access ------------------------------------------------------------------

@description('Users without a bucket mapping get a personal bucket on first use (ACCESS_AUTH_AUTO_CREATE_BUCKETS).')
param autoCreateBuckets bool = true

@description('How long identities, API keys and limits are cached (ACCESS_CACHE_TTL).')
param cacheTtl string = '30s'

// Sizing ----------------------------------------------------------------------

@description('PostgreSQL compute size.')
param postgresSkuName string = 'Standard_B1ms'

@description('PostgreSQL tier; must match postgresSkuName.')
@allowed(['Burstable', 'GeneralPurpose', 'MemoryOptimized'])
param postgresTier string = 'Burstable'

@description('PostgreSQL major version.')
param postgresVersion string = '17'

@description('PostgreSQL storage in GB.')
param postgresStorageSizeGB int = 32

@description('Azure Cache for Redis Basic size: 0 (C0, 250 MB) to 6 (C6, 53 GB).')
@minValue(0)
@maxValue(6)
param redisCapacity int = 0

@description('Envoy replicas.')
param envoyMinReplicas int = 1
param envoyMaxReplicas int = 5

@description('llm-access replicas.')
param llmAccessMinReplicas int = 1
param llmAccessMaxReplicas int = 5

@description('Spread the Container Apps environment over availability zones.')
param zoneRedundant bool = false

@description('Key Vault purge protection. A purge-protected vault blocks its name for 90 days after deletion.')
param keyVaultPurgeProtection bool = true

@description('Days of logs kept in Log Analytics.')
param logRetentionDays int = 30

@description('Address space of the virtual network: a /23 for Container Apps and a /24 for private endpoints are taken from it.')
param vnetAddressPrefix string = '10.40.0.0/16'

// Access logs (OpenTelemetry) --------------------------------------------------

@description('Azure Monitor OTLP logs endpoint (Application Insights > OTLP Connection Info). Empty: the collector writes the records to the console log instead.')
param otlpLogsEndpoint string = ''

@description('Resource ID of the data collection rule behind otlpLogsEndpoint. Envoy\'s identity gets Monitoring Metrics Publisher on it.')
param otlpDataCollectionRuleResourceId string = ''

// ---------------------------------------------------------------------------
// Names
// ---------------------------------------------------------------------------

var suffix = uniqueString(subscription().id, resourceGroup().id, environmentName)
var base = '${namePrefix}-${environmentName}'
var names = {
  logAnalytics: 'log-${base}'
  vnet: 'vnet-${base}'
  registry: take('cr${namePrefix}${environmentName}${suffix}', 50)
  keyVault: take('kv${namePrefix}${environmentName}${suffix}', 24)
  redis: 'redis-${base}-${take(suffix, 6)}'
  postgres: 'psql-${base}-${take(suffix, 6)}'
  environment: 'cae-${base}'
  envoyApp: 'ca-${base}-envoy'
  llmAccessApp: 'ca-${base}-llm-access'
  dbInitJob: 'caj-${base}-db-init'
  entraApp: '${base}-${suffix}'
}

var databaseName = 'access'
var redisKeySecretName = 'redis-primary-key'
var upstreamAuthSecretName = 'upstream-auth'
var useUpstreamAuth = !empty(upstreamAuthHeaderName) && !empty(upstreamAuthValue)
var useAzureMonitor = !empty(otlpLogsEndpoint)

// ---------------------------------------------------------------------------
// Monitoring and network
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

module vnet 'br/public:avm/res/network/virtual-network:0.11.0' = {
  name: 'vnet'
  params: {
    name: names.vnet
    location: location
    tags: tags
    addressPrefixes: [vnetAddressPrefix]
    subnets: [
      {
        // Container Apps environment (workload profiles): delegated, /23.
        name: 'snet-container-apps'
        addressPrefix: cidrSubnet(vnetAddressPrefix, 23, 0)
        delegation: 'Microsoft.App/environments'
      }
      {
        // Private endpoints of PostgreSQL, Redis and Key Vault.
        name: 'snet-private-endpoints'
        addressPrefix: cidrSubnet(vnetAddressPrefix, 24, 2)
      }
    ]
  }
}

var containerAppsSubnetId = vnet.outputs.subnetResourceIds[0]
var privateEndpointSubnetId = vnet.outputs.subnetResourceIds[1]

var privateDnsZoneNames = {
  postgres: 'privatelink.postgres.database.azure.com'
  redis: 'privatelink.redis.cache.windows.net'
  keyVault: 'privatelink.vaultcore.azure.net'
}

module privateDnsZones 'br/public:avm/res/network/private-dns-zone:0.8.1' = [
  for zone in items(privateDnsZoneNames): {
    name: 'dns-${zone.key}'
    params: {
      name: zone.value
      tags: tags
      virtualNetworkLinks: [
        {
          virtualNetworkResourceId: vnet.outputs.resourceId
          registrationEnabled: false
        }
      ]
    }
  }
]

// items() sorts by key: keyVault, postgres, redis.
var dnsZoneKeyVaultId = privateDnsZones[0].outputs.resourceId
var dnsZonePostgresId = privateDnsZones[1].outputs.resourceId
var dnsZoneRedisId = privateDnsZones[2].outputs.resourceId

// ---------------------------------------------------------------------------
// Microsoft Entra ID: the gateway's app registration
// ---------------------------------------------------------------------------

module entraApp 'modules/entra-app.bicep' = if (empty(entraApiAppId)) {
  name: 'entraApp'
  params: {
    uniqueName: names.entraApp
    displayName: entraAppDisplayName
    appRoleAssignmentRequired: entraAppRoleAssignmentRequired
  }
}

var apiAppId = empty(entraApiAppId) ? entraApp!.outputs.appId : entraApiAppId
var apiIdentifierUri = empty(entraApiAppId) ? entraApp!.outputs.identifierUri : entraApiIdentifierUri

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
    publicNetworkAccess: 'Enabled'
    zoneRedundancy: 'Disabled'
  }
}

// Secrets for Envoy: the Redis access key (exported by the Redis module) and the
// optional LLM backend credential. Reached through a private endpoint only.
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
    publicNetworkAccess: 'Disabled'
    networkAcls: { bypass: 'AzureServices', defaultAction: 'Deny' }
    privateEndpoints: [
      {
        subnetResourceId: privateEndpointSubnetId
        privateDnsZoneGroup: { privateDnsZoneGroupConfigs: [{ privateDnsZoneResourceId: dnsZoneKeyVaultId }] }
      }
    ]
    secrets: useUpstreamAuth ? [{ name: upstreamAuthSecretName, value: upstreamAuthValue }] : []
  }
}

// ---------------------------------------------------------------------------
// Azure Cache for Redis (Basic): the rate limit counters
// ---------------------------------------------------------------------------

// The rate limit server signs in with the access key (it has no Entra support),
// over TLS on port 6380. The key goes to Key Vault, not into the template outputs.
module redis 'br/public:avm/res/cache/redis:0.18.1' = {
  name: 'redis'
  params: {
    name: names.redis
    location: location
    tags: tags
    skuName: 'Basic'
    capacity: redisCapacity
    redisVersion: '6'
    enableNonSslPort: false
    minimumTlsVersion: '1.2'
    disableAccessKeyAuthentication: false
    publicNetworkAccess: 'Disabled'
    availabilityZones: []
    privateEndpoints: [
      {
        subnetResourceId: privateEndpointSubnetId
        privateDnsZoneGroup: { privateDnsZoneGroupConfigs: [{ privateDnsZoneResourceId: dnsZoneRedisId }] }
      }
    ]
    secretsExportConfiguration: {
      keyVaultResourceId: keyVault.outputs.resourceId
      primaryAccessKeyName: redisKeySecretName
    }
  }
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
    location: location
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
    publicNetworkAccess: 'Disabled'
    privateEndpoints: [
      {
        subnetResourceId: privateEndpointSubnetId
        privateDnsZoneGroup: { privateDnsZoneGroupConfigs: [{ privateDnsZoneResourceId: dnsZonePostgresId }] }
      }
    ]
  }
}

// ---------------------------------------------------------------------------
// Container Apps environment
// ---------------------------------------------------------------------------

module containerAppsEnvironment 'br/public:avm/res/app/managed-environment:0.17.1' = {
  name: 'containerAppsEnvironment'
  params: {
    name: names.environment
    location: location
    tags: tags
    infrastructureSubnetResourceId: containerAppsSubnetId
    internal: false // Envoy has a public endpoint
    publicNetworkAccess: 'Enabled'
    zoneRedundant: zoneRedundant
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
var placeholderImage = 'mcr.microsoft.com/k8se/quickstart:latest' // listens on port 80
var placeholderJobImage = 'mcr.microsoft.com/k8se/quickstart-jobs:latest'

var registryServer = registry.outputs.loginServer
// Built from the name, not taken from the module: the server's Entra administrator
// (the db-init job) needs it, so the server is deployed after the job. Public cloud.
var postgresFqdn = '${names.postgres}.postgres.database.azure.com'

// llm-access: ext_authz (gRPC 9001) and the API key endpoints (HTTP 8080). Only
// reachable inside the environment, over TCP ingress, so Envoy talks to it directly.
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
              { name: 'ACCESS_AUTH_AUTO_CREATE_BUCKETS', value: autoCreateBuckets ? 'true' : 'false' }
              { name: 'ACCESS_CACHE_TTL', value: cacheTtl }
            ]
          }
    ]
  }
}

// Envoy's configuration: envoy/envoy.azure.yaml with the placeholders filled in.
var loginEndpoint = environment().authentication.loginEndpoint // https://login.microsoftonline.com/
var loginHost = replace(replace(loginEndpoint, 'https://', ''), '/', '')
var jwtAudiences = join(map(filter([apiAppId, apiIdentifierUri], a => !empty(a)), a => '"${a}"'), ', ')
var llmBackendTransportSocket = llmBackendTls
  ? '{ name: envoy.transport_sockets.tls, typed_config: { "@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.UpstreamTlsContext, sni: "${llmBackendHost}", common_tls_context: { validation_context: { trusted_ca: { filename: /etc/ssl/certs/ca-certificates.crt }, match_typed_subject_alt_names: [ { san_type: DNS, matcher: { exact: "${llmBackendHost}" } } ] } } } }'
  : '{ name: envoy.transport_sockets.raw_buffer, typed_config: { "@type": type.googleapis.com/envoy.extensions.transport_sockets.raw_buffer.v3.RawBuffer } }'
var upstreamAuthHeader = useUpstreamAuth
  ? '{ header: { key: "${toLower(upstreamAuthHeaderName)}", value: "%ENVIRONMENT(UPSTREAM_AUTH)%" }, append_action: OVERWRITE_IF_EXISTS_OR_ADD }'
  : ''

var envoyConfig = replace(
  replace(
    replace(
      replace(
        replace(
          replace(
            replace(
              replace(
                replace(
                  loadTextContent('../envoy/envoy.azure.yaml'),
                  '__JWT_ISSUER__',
                  '${loginEndpoint}${tenant().tenantId}/v2.0'
                ),
                '__JWT_AUDIENCES__',
                jwtAudiences
              ),
              '__JWKS_URI__',
              '${loginEndpoint}${tenant().tenantId}/discovery/v2.0/keys'
            ),
            '__JWKS_HOST__',
            loginHost
          ),
          '__LLM_ACCESS_HOST__',
          deployApps ? llmAccessApp!.outputs.fqdn : ''
        ),
        '__LLM_BACKEND_HOST__',
        llmBackendHost
      ),
      '__LLM_BACKEND_PORT__',
      string(llmBackendPort)
    ),
    '__LLM_BACKEND_TRANSPORT_SOCKET__',
    llmBackendTransportSocket
  ),
  '__UPSTREAM_AUTH_HEADER__',
  upstreamAuthHeader
)

var otelAccessLogConfig = loadTextContent('../otel-collector/access-log.yaml')
var otelExporterConfig = useAzureMonitor
  ? loadTextContent('../otel-collector/azure.yaml')
  : loadTextContent('../otel-collector/console.yaml')

// Envoy + rate limit server (one container), and the OpenTelemetry Collector as a
// sidecar for the access logs. Public HTTPS ingress; TLS ends at the ingress.
// The system-assigned identity pulls the images, reads the Key Vault secrets and,
// in the collector (otel-collector/azure.yaml), sends to Azure Monitor.
module envoyApp 'br/public:avm/res/app/container-app:0.23.1' = if (deployApps) {
  name: 'envoyApp'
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
            { name: 'otel-access-log', value: otelAccessLogConfig }
            { name: 'otel-exporter', value: otelExporterConfig }
            { name: 'redis-key', keyVaultUrl: '${keyVault.outputs.uri}secrets/${redisKeySecretName}', identity: 'System' }
          ],
          useUpstreamAuth
            ? [
                {
                  name: upstreamAuthSecretName
                  keyVaultUrl: '${keyVault.outputs.uri}secrets/${upstreamAuthSecretName}'
                  identity: 'System'
                }
              ]
            : []
        )
    volumes: bootstrapEnvoy
      ? []
      : [
          {
            name: 'envoy-config'
            storageType: 'Secret'
            secrets: [{ secretRef: 'envoy-config', path: 'envoy.yaml' }]
          }
          {
            name: 'otel-config'
            storageType: 'Secret'
            secrets: [
              { secretRef: 'otel-access-log', path: 'access-log.yaml' }
              { secretRef: 'otel-exporter', path: 'exporter.yaml' }
            ]
          }
        ]
    containers: bootstrapEnvoy
      ? [{ name: 'envoy', image: placeholderImage, resources: { cpu: json('0.5'), memory: '1Gi' } }]
      : [
          {
            name: 'envoy'
            image: '${registryServer}/llm-envoy:${imageTag}'
            args: ['envoy', '-c', '/etc/envoy-azure/envoy.yaml']
            resources: { cpu: json('0.5'), memory: '1Gi' }
            env: concat(
              [
                // Rate limit server (envoyproxy/ratelimit); fixed settings in envoy/Dockerfile.
                { name: 'REDIS_URL', value: '${redis.outputs.hostName}:${redis.outputs.sslPort}' }
                { name: 'REDIS_TLS', value: 'true' }
                { name: 'REDIS_AUTH', secretRef: 'redis-key' }
                { name: 'LOG_LEVEL', value: 'warn' }
                // Secret volumes don't start a new revision: this does, when the configuration changes.
                { name: 'CONFIG_HASH', value: uniqueString(envoyConfig, otelAccessLogConfig, otelExporterConfig) }
              ],
              useUpstreamAuth ? [{ name: 'UPSTREAM_AUTH', secretRef: upstreamAuthSecretName }] : []
            )
            volumeMounts: [{ volumeName: 'envoy-config', mountPath: '/etc/envoy-azure' }]
          }
          {
            name: 'otel-collector'
            image: '${registryServer}/${otelCollectorImage}'
            args: ['--config=/etc/otelcol/access-log.yaml', '--config=/etc/otelcol/exporter.yaml']
            resources: { cpu: json('0.25'), memory: '0.5Gi' }
            env: useAzureMonitor ? [{ name: 'AZURE_MONITOR_LOGS_ENDPOINT', value: otlpLogsEndpoint }] : []
            volumeMounts: [{ volumeName: 'otel-config', mountPath: '/etc/otelcol' }]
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
        env: [
          { name: 'PGHOST', value: postgresFqdn }
          { name: 'PGPORT', value: '5432' }
          { name: 'PGUSER', value: names.dbInitJob } // its Entra administrator role
          { name: 'PGSSLMODE', value: 'verify-full' }
          { name: 'PGSSLROOTCERT', value: 'system' }
          { name: 'APP_DATABASE', value: databaseName }
          { name: 'APP_ROLE', value: names.llmAccessApp }
          { name: 'APP_ROLE_OBJECT_ID', value: llmAccessApp!.outputs.systemAssignedMIPrincipalId! }
          { name: 'APP_ROLE_TYPE', value: 'service' }
        ]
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

// The collector sends the access logs to the data collection rule.
module otlpPublisher 'br/public:avm/ptn/authorization/resource-role-assignment:0.1.2' = if (deployApps && useAzureMonitor && !empty(otlpDataCollectionRuleResourceId)) {
  name: 'otlpPublisher'
  scope: resourceGroup(split(otlpDataCollectionRuleResourceId, '/')[2], split(otlpDataCollectionRuleResourceId, '/')[4])
  params: {
    resourceId: otlpDataCollectionRuleResourceId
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
output entraApiScope string = '${empty(apiIdentifierUri) ? apiAppId : apiIdentifierUri}/.default'

@description('Token endpoint of the tenant.')
output entraTokenEndpoint string = '${loginEndpoint}${tenant().tenantId}/oauth2/v2.0/token'

output registryName string = registry.outputs.name
output registryLoginServer string = registryServer
output envoyAppName string = names.envoyApp
output llmAccessAppName string = names.llmAccessApp
output dbInitJobName string = names.dbInitJob
output postgresServerName string = postgres.outputs.name
output postgresFqdn string = postgresFqdn
