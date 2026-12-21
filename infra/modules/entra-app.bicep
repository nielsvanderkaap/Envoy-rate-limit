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

// Scope and app role values must differ: Entra refuses duplicates (DuplicateValue).
var scopeValue = 'Gateway.Access' // delegated: users
var roleValue = 'Gateway.Access.All' // application: client credentials

resource app 'Microsoft.Graph/applications@v1.0' = {
  uniqueName: uniqueName
  displayName: displayName
  signInAudience: 'AzureADMyOrg'
  identifierUris: ['api://${tenant().tenantId}/${uniqueName}']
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
  ]
}

resource servicePrincipal 'Microsoft.Graph/servicePrincipals@v1.0' = {
  appId: app.appId
  appRoleAssignmentRequired: appRoleAssignmentRequired
}

@description('Application (client) ID: the audience of the access tokens.')
output appId string = app.appId

@description('Application ID URI, for scopes such as <uri>/.default.')
output identifierUri string = app.identifierUris[0]
