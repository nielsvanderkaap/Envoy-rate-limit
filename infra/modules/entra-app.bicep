// The gateway's app registration in Microsoft Entra ID: the API that callers get
// access tokens for. Envoy accepts v2.0 access tokens whose audience is this app.
//
// Microsoft Graph resources have no Azure Verified Module: this uses the Microsoft
// Graph Bicep extension (bicepconfig.json). The deploying user needs permission to
// create app registrations (for example the Application Developer role).
extension microsoftGraphV1

@description('Stable unique name of the app registration; redeploying with the same name updates it.')
param uniqueName string

@description('Display name of the app registration.')
param displayName string

@description('Only callers (users, groups, applications) assigned to the app can get a token for it.')
param appRoleAssignmentRequired bool

@description('Client IDs of applications that may request the delegated scope without asking users for consent, such as the portal.')
param preAuthorizedClientAppIds string[] = []

// Scope and app role values must differ: Entra refuses duplicates (DuplicateValue).
var scopeValue = 'Gateway.Access' // delegated: users
var roleValue = 'Gateway.Access.All' // application: client credentials
// Roles llm-access reads from the roles claim (ACCESS_AUTH_ADMIN_ROLE / _USER_ROLE).
var adminRoleValue = 'Gateway.Admin'
var userRoleValue = 'Gateway.User'

resource app 'Microsoft.Graph/applications@v1.0' = {
  uniqueName: uniqueName
  displayName: displayName
  signInAudience: 'AzureADMyOrg'
  identifierUris: []
  api: {
    // v2.0 tokens: issuer https://login.microsoftonline.com/<tenant>/v2.0, audience
    // the app ID, client in azp. Envoy and llm-access expect these.
    requestedAccessTokenVersion: 2
    oauth2PermissionScopes: [
      {
        id: guid(uniqueName, 'scope', scopeValue)
        value: scopeValue
        type: 'User'
        isEnabled: true
        adminConsentDisplayName: 'Use the LLM gateway'
        adminConsentDescription: 'Call LLMs through the gateway on behalf of the signed-in user.'
        userConsentDisplayName: 'Use the LLM gateway'
        userConsentDescription: 'Call LLMs through the gateway on your behalf.'
      }
    ]
    // The scope's id is fixed (a guid of the unique name), so a client can be
    // pre-authorized in the same deployment that creates the scope.
    preAuthorizedApplications: map(preAuthorizedClientAppIds, id => {
      appId: id
      delegatedPermissionIds: [guid(uniqueName, 'scope', scopeValue)]
    })
  }
  appRoles: [
    {
      id: guid(uniqueName, 'role', roleValue)
      value: roleValue
      allowedMemberTypes: ['Application']
      isEnabled: true
      displayName: 'Use the LLM gateway'
      description: 'Call LLMs through the gateway as an application (client credentials).'
    }
    {
      id: guid(uniqueName, 'role', adminRoleValue)
      value: adminRoleValue
      allowedMemberTypes: ['User', 'Application']
      isEnabled: true
      displayName: 'LLM gateway administrator'
      description: 'Manage models, client applications, their limits and everyone\'s API keys (admin API).'
    }
    {
      id: guid(uniqueName, 'role', userRoleValue)
      value: userRoleValue
      allowedMemberTypes: ['User', 'Application']
      isEnabled: true
      displayName: 'LLM gateway API key user'
      description: 'Manage your own API keys, for client applications that allow self-service.'
    }
  ]
}

resource servicePrincipal 'Microsoft.Graph/servicePrincipals@v1.0' = {
  appId: app.appId
  appRoleAssignmentRequired: appRoleAssignmentRequired
}

@description('Application (client) ID: the audience of the access tokens.')
output appId string = app.appId

// No application ID URI: clients use the app ID itself in scopes (<appId>/.default),
// which the v2.0 endpoint accepts. A URI with the app ID (api://<appId>) can't be set
// here, as a resource can't reference its own appId.
@description('Application ID URI, for scopes such as <uri>/.default; empty when the app has none (use the app ID).')
output identifierUri string = empty(app.identifierUris) ? '' : app.identifierUris[0]

@description('Value of the delegated scope, for scopes such as <uri>/Gateway.Access.')
output scope string = scopeValue
