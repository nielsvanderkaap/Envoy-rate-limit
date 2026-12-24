// Two test client applications of the gateway in Microsoft Entra ID, each with an
// administrator's consent for the gateway's scope Gateway.Access (and the OpenID
// Connect scopes it signs in with), and the security group agentic-developers:
//
//   agentic development  a public client (no secret): the device code flow, or the
//                        authorization code flow with PKCE on http://localhost, as
//                        coding agents and CLIs use. Members of agentic-developers
//                        may create their own API keys for it (its self-service
//                        group, set by db-init).
//   Open WebUI           a web app (confidential client) that signs users in with
//                        OpenID Connect at <openWebUiUrl>/oauth/oidc/callback. Its
//                        client secret isn't created here (see infra/README.md).
//
// main.bicep has db-init register both as client applications with limits.
//
// The consent is granted here, for the whole tenant (oauth2PermissionGrants,
// AllPrincipals), so the deploying user needs a role that may grant it, such as
// Cloud Application Administrator, and may create security groups.
extension microsoftGraphV1

@description('Environment name, for display names.')
param environmentName string

@description('Prefix of the unique names of the app registrations and the group; redeploying with the same prefix updates them.')
param uniqueNamePrefix string

@description('The gateway\'s application (client) ID.')
param gatewayAppId string

@description('ID of the gateway\'s delegated scope Gateway.Access, for requiredResourceAccess. Empty (an existing gateway app registration): consent is still granted, but the scope isn\'t listed under API permissions.')
param gatewayScopeId string = ''

@description('Open WebUI\'s base URL: its redirect URI is <url>/oauth/oidc/callback.')
param openWebUiUrl string

@description('Object IDs of users or groups to add to agentic-developers.')
param agenticDeveloperIds string[] = []

var gatewayScope = 'Gateway.Access'

// Microsoft Graph and its delegated OpenID Connect permissions.
var graphAppId = '00000003-0000-0000-c000-000000000000'
var graphScopeIds = {
  openid: '37f7f235-527c-4136-accd-4a02d197296e'
  profile: '14dad69e-099b-42c9-810b-d002981feec1'
  email: '64a6cdd6-aab1-4aaf-94b8-3cc8405e90d0'
  offline_access: '7427e0e9-2fba-42fe-b0c0-848c9e6a8182'
}

// The API permissions an app registration lists: the Graph scopes, and the
// gateway's scope when its ID is known.
func permissions(graphScopes string[], graphScopeIds object, graphAppId string, gatewayAppId string, gatewayScopeId string) object[] =>
  concat(
    [
      {
        resourceAppId: graphAppId
        resourceAccess: map(graphScopes, s => { id: graphScopeIds[s], type: 'Scope' })
      }
    ],
    empty(gatewayScopeId) ? [] : [{ resourceAppId: gatewayAppId, resourceAccess: [{ id: gatewayScopeId, type: 'Scope' }] }]
  )

var agenticGraphScopes = ['openid', 'profile', 'offline_access']
var openWebUiGraphScopes = ['openid', 'profile', 'email', 'offline_access']

resource gatewaySp 'Microsoft.Graph/servicePrincipals@v1.0' existing = {
  appId: gatewayAppId
}

resource graphSp 'Microsoft.Graph/servicePrincipals@v1.0' existing = {
  appId: graphAppId
}

// --- Agentic development --------------------------------------------------------

resource agenticApp 'Microsoft.Graph/applications@v1.0' = {
  uniqueName: '${uniqueNamePrefix}-agentic'
  displayName: 'LLM gateway test: agentic development (${environmentName})'
  signInAudience: 'AzureADMyOrg'
  // A public client: the device code flow, and the authorization code flow with
  // PKCE on a loopback redirect URI (any port).
  isFallbackPublicClient: true
  publicClient: {
    redirectUris: ['http://localhost']
  }
  requiredResourceAccess: permissions(agenticGraphScopes, graphScopeIds, graphAppId, gatewayAppId, gatewayScopeId)
}

resource agenticSp 'Microsoft.Graph/servicePrincipals@v1.0' = {
  appId: agenticApp.appId
}

resource agenticGatewayConsent 'Microsoft.Graph/oauth2PermissionGrants@v1.0' = {
  clientId: agenticSp.id
  consentType: 'AllPrincipals'
  resourceId: gatewaySp.id
  scope: gatewayScope
}

resource agenticGraphConsent 'Microsoft.Graph/oauth2PermissionGrants@v1.0' = {
  clientId: agenticSp.id
  consentType: 'AllPrincipals'
  resourceId: graphSp.id
  scope: join(agenticGraphScopes, ' ')
}

// Its users' self-service group: members (also through nested groups) may create
// their own API keys for the agentic development client application.
resource agenticDevelopers 'Microsoft.Graph/groups@v1.0' = {
  uniqueName: '${uniqueNamePrefix}-agentic-developers'
  displayName: 'agentic-developers (${environmentName})'
  description: 'May create their own LLM gateway API keys for the agentic development client application.'
  mailEnabled: false
  mailNickname: '${uniqueNamePrefix}-agentic-developers'
  securityEnabled: true
  // The deploying identity owns it, so it can manage the members.
  owners: {
    relationships: [deployer().objectId]
  }
  members: {
    relationships: agenticDeveloperIds
  }
}

// --- Open WebUI -------------------------------------------------------------------

resource openWebUiApp 'Microsoft.Graph/applications@v1.0' = {
  uniqueName: '${uniqueNamePrefix}-openwebui'
  displayName: 'LLM gateway test: Open WebUI (${environmentName})'
  signInAudience: 'AzureADMyOrg'
  web: {
    redirectUris: ['${openWebUiUrl}/oauth/oidc/callback']
    implicitGrantSettings: { enableAccessTokenIssuance: false, enableIdTokenIssuance: false }
  }
  requiredResourceAccess: permissions(openWebUiGraphScopes, graphScopeIds, graphAppId, gatewayAppId, gatewayScopeId)
}

resource openWebUiSp 'Microsoft.Graph/servicePrincipals@v1.0' = {
  appId: openWebUiApp.appId
}

resource openWebUiGatewayConsent 'Microsoft.Graph/oauth2PermissionGrants@v1.0' = {
  clientId: openWebUiSp.id
  consentType: 'AllPrincipals'
  resourceId: gatewaySp.id
  scope: gatewayScope
}

resource openWebUiGraphConsent 'Microsoft.Graph/oauth2PermissionGrants@v1.0' = {
  clientId: openWebUiSp.id
  consentType: 'AllPrincipals'
  resourceId: graphSp.id
  scope: join(openWebUiGraphScopes, ' ')
}

@description('Application (client) ID of the agentic development client.')
output agenticAppId string = agenticApp.appId

@description('Application (client) ID of the Open WebUI client.')
output openWebUiAppId string = openWebUiApp.appId

@description('Object ID of agentic-developers: the groups claim carries it.')
output agenticDevelopersGroupId string = agenticDevelopers.id
