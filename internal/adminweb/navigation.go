package adminweb

import (
	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/webassets"
)

// AccessNavigation supplies the same policy used by the destination handlers.
func AccessNavigation(actor *models.User, own, visited *models.ListeningProfile, section string) webassets.NavAccess {
	return webassets.AccessNavigation(actor, own, visited, section, webassets.NavPermissions{
		Account:  admin.AuthorizeAction(actor, admin.ManageAccount, nil) == nil,
		Catalog:  admin.AuthorizeAction(actor, admin.ManageCatalog, nil) == nil,
		Accounts: admin.AuthorizeAction(actor, admin.ManageAccounts, nil) == nil,
		Server:   admin.AuthorizeAction(actor, admin.ManageServer, nil) == nil,
		ManageProfile: func(profile *models.ListeningProfile) bool {
			return admin.AuthorizeAction(actor, admin.ManageProfile, profile) == nil
		},
	})
}
