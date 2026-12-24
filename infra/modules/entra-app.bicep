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
// Both need an administrator's consent for each client: users can't consent to
// the scope themselves, and no client is pre-authorized.
var scopeValue = 'Gateway.Access' // delegated: users
var roleValue = 'Gateway.Access.All' // application: client credentials
// The role llm-access reads from the roles claim (ACCESS_AUTH_ADMIN_ROLE).
var adminRoleValue = 'Gateway.Admin'
// Replaced by self-service groups: disabled, as Entra deletes only disabled app
// roles. Remove it from appRoles once this is deployed everywhere.
var userRoleValue = 'Gateway.User'

resource app 'Microsoft.Graph/applications@v1.0' = {
  uniqueName: uniqueName
  displayName: displayName
  signInAudience: 'AzureADMyOrg'
  identifierUris: []
  // The groups claim in the access tokens for this API: the object IDs of the
  // security groups the user is a member of, nested memberships included. A client
  // application's self-service group (in llm-access) is one of them. Over 200 groups,
  // Entra leaves the claim out (overage), and llm-access allows no self-service.
  groupMembershipClaims: 'SecurityGroup'
  api: {
    // v2.0 tokens: issuer https://login.microsoftonline.com/<tenant>/v2.0, audience
    // the app ID, client in azp. Envoy and llm-access expect these.
    requestedAccessTokenVersion: 2
    oauth2PermissionScopes: [
      {
        id: guid(uniqueName, 'scope', scopeValue)
        value: scopeValue
        // Admin: only an administrator can consent, for each client application
        // (API permissions → Grant admin consent on the client's app registration).
        type: 'Admin'
        isEnabled: true
        adminConsentDisplayName: 'Use the LLM gateway'
        adminConsentDescription: 'Call LLMs through the gateway on behalf of the signed-in user.'
      }
    ]
    // No pre-authorized clients: pre-authorization is consent without an
    // administrator. Empty rather than left out, so a redeploy clears any.
    preAuthorizedApplications: []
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
      isEnabled: false
      displayName: 'LLM gateway API key user (no longer used)'
      description: 'No longer used: members of a client application\'s self-service group manage their own API keys.'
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

@description('ID of the delegated scope, for a client\'s requiredResourceAccess.')
output scopeId string = guid(uniqueName, 'scope', scopeValue)
