// The portal's app registration in Microsoft Entra ID: a single-page application
// that signs users in with the authorization code flow and PKCE, as a public client
// (no secrets or certificates). Its access tokens are for the gateway's API
// (Gateway.Access), a scope only an administrator can consent to: like any other
// client of the gateway, the portal works once an administrator has granted consent
// on this app registration (API permissions → Grant admin consent). It declares the
// scope below, so that grant covers it.
//
// Microsoft Graph resources have no Azure Verified Module: this uses the Microsoft
// Graph Bicep extension (bicepconfig.json).
extension microsoftGraphV1

@description('Stable unique name of the app registration; redeploying with the same name updates it.')
param uniqueName string

@description('Display name of the app registration.')
param displayName string

@description('The portal\'s base URL, https://<host>, for its redirect URIs.')
param portalUrl string

@description('The gateway\'s application (client) ID, whose delegated scope the portal requests.')
param gatewayAppId string

@description('ID of the gateway\'s delegated scope Gateway.Access. Empty: not declared here (an existing gateway app registration); add the API permission by hand.')
param gatewayScopeId string = ''

// Microsoft Graph and its delegated OpenID Connect permissions, declared so an
// administrator can grant consent for them on the app registration.
var graphAppId = '00000003-0000-0000-c000-000000000000'
var graphScopes = {
  openid: '37f7f235-527c-4136-accd-4a02d197296e'
  profile: '14dad69e-099b-42c9-810b-d002981feec1'
}

resource app 'Microsoft.Graph/applications@v1.0' = {
  uniqueName: uniqueName
  displayName: displayName
  signInAudience: 'AzureADMyOrg'
  // SPA redirect URIs: the authorization code flow with PKCE, with CORS on the token
  // endpoint. /signed-out is the post-logout redirect, which must be registered too.
  spa: {
    redirectUris: ['${portalUrl}/callback', '${portalUrl}/signed-out']
  }
  // No implicit flow: tokens never travel in the URL fragment.
  web: {
    implicitGrantSettings: { enableAccessTokenIssuance: false, enableIdTokenIssuance: false }
  }
  requiredResourceAccess: concat(
    [
      {
        resourceAppId: graphAppId
        resourceAccess: map(items(graphScopes), s => { id: s.value, type: 'Scope' })
      }
    ],
    empty(gatewayScopeId)
      ? []
      : [
          {
            resourceAppId: gatewayAppId
            resourceAccess: [{ id: gatewayScopeId, type: 'Scope' }]
          }
        ]
  )
}

resource servicePrincipal 'Microsoft.Graph/servicePrincipals@v1.0' = {
  appId: app.appId
}

@description('Application (client) ID of the portal.')
output appId string = app.appId
