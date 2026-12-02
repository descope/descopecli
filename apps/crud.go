package apps

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/descope/descopecli/shared"
	"github.com/descope/go-sdk/descope"
)

func Create(args []string) error {
	req, err := createReq("", args[0])
	if err != nil {
		return err
	}

	appID, secret, err := shared.Descope.Management.ThirdPartyApplication().CreateApplication(context.Background(), req)
	if err != nil {
		return err
	}

	app, err := shared.Descope.Management.ThirdPartyApplication().LoadApplication(context.Background(), appID)
	if err != nil {
		return err
	}

	m := map[string]any{}
	m["app"] = app
	m["secret"] = secret

	shared.ExitWithMap(m, "Created new inbound app")
	return nil
}

func Update(args []string) error {
	req, err := createReq(args[0], args[1])
	if err != nil {
		return err
	}

	if err := shared.Descope.Management.ThirdPartyApplication().UpdateApplication(context.Background(), req); err != nil {
		return err
	}

	app, err := shared.Descope.Management.ThirdPartyApplication().LoadApplication(context.Background(), args[0])
	if err != nil {
		return err
	}

	shared.ExitWithResult(app, "app", "Updated inbound app")
	return nil
}

func Delete(args []string) error {
	return shared.Descope.Management.ThirdPartyApplication().DeleteApplication(context.Background(), args[0])
}

func Load(args []string) error {
	app, err := shared.Descope.Management.ThirdPartyApplication().LoadApplication(context.Background(), args[0])
	if err != nil {
		return err
	}

	shared.ExitWithResult(app, "app", "Loaded inbound app")
	return nil
}

func LoadAll(_ []string) error {
	apps, _, err := shared.Descope.Management.ThirdPartyApplication().LoadAllApplications(context.Background(), nil)
	if err != nil {
		return err
	}

	shared.ExitWithSlice(apps, "apps", "App", "Loaded", "inbound app", "inbound apps")
	return nil
}

func LoadSecret(args []string) error {
	secret, err := shared.Descope.Management.ThirdPartyApplication().GetApplicationSecret(context.Background(), args[0])
	if err != nil {
		return err
	}

	shared.ExitWithResult(secret, "secret", "Loaded secret for inbound app")
	return nil
}

func RotateSecret(args []string) error {
	secret, err := shared.Descope.Management.ThirdPartyApplication().RotateApplicationSecret(context.Background(), args[0])
	if err != nil {
		return err
	}

	shared.ExitWithResult(secret, "secret", "Rotated secret for inbound app")
	return nil
}

func createReq(id, name string) (req *descope.ThirdPartyApplicationRequest, err error) {
	req = &descope.ThirdPartyApplicationRequest{
		ID:                   id,
		Name:                 name,
		Description:          Flags.Description,
		LoginPageURL:         Flags.FlowHostingURL,
		ApprovedCallbackUrls: Flags.CallbackURLs,
	}

	if Flags.FlowHostingURL == "" {
		return nil, errors.New("inbound apps require a flow hosting url")
	}

	if len(Flags.PermissionScopes) == 0 {
		return nil, errors.New("inbound apps require at least one permission scope")
	}

	req.PermissionsScopes, err = parseScopes(Flags.PermissionScopes, "permission", "roles")
	if err != nil {
		return nil, err
	}

	attributeScopes, err := parseScopes(Flags.AttributeScopes, "attribute", "user attributes")
	if err != nil {
		return nil, err
	}
	req.ScopeClaimMapping = attributeScopesToClaimMapping(attributeScopes)

	return req, nil
}

var attributeClaims = map[string]map[string]string{
	"email": {
		"email":          "{{user.email}}",
		"email_verified": "{{user.verifiedEmail}}",
	},
	"verifiedEmail": {"email_verified": "{{user.verifiedEmail}}"},
	"phone": {
		"phone_number":          "{{user.phone}}",
		"phone_number_verified": "{{user.verifiedPhone}}",
	},
	"verifiedPhone": {"phone_number_verified": "{{user.verifiedPhone}}"},
	"displayName":   {"name": "{{user.name}}"},
	"givenName":     {"given_name": "{{user.givenName}}"},
	"familyName":    {"family_name": "{{user.familyName}}"},
	"middleName":    {"middle_name": "{{user.middleName}}"},
	"picture":       {"picture": "{{user.picture}}"},
	"loginId":       {"loginId": "{{user.loginIds}}"},
}

const customAttributesPrefix = "customAttributes."

func attributeScopesToClaimMapping(scopes []*descope.ThirdPartyApplicationScope) []*descope.ThirdPartyApplicationScopeClaimMapping {
	mappings := []*descope.ThirdPartyApplicationScopeClaimMapping{}
	for _, scope := range scopes {
		claims := map[string]string{}
		for _, attribute := range scope.Values {
			maps.Copy(claims, attributeClaims[attribute])
			if name, found := strings.CutPrefix(attribute, customAttributesPrefix); found && name != "" {
				claims[name] = "{{user.customAttributes." + name + "}}"
			}
		}
		mappings = append(mappings, &descope.ThirdPartyApplicationScopeClaimMapping{Scope: scope.Name, Description: scope.Description, Claims: claims, Mandatory: true})
	}
	return mappings
}

func parseScopes(strs []string, kind string, values string) ([]*descope.ThirdPartyApplicationScope, error) {
	if len(strs)%3 != 0 {
		return nil, errors.New(kind + " scopes must be a comma separated string with a name, a description, and a list of " + values + " separated by pipe characters (or a single hyphen character for no " + values + ")")
	}
	scopes := []*descope.ThirdPartyApplicationScope{}
	for i := 0; i < len(strs); i += 3 {
		scope := &descope.ThirdPartyApplicationScope{Name: strs[i], Description: strs[i+1]}
		if scope.Name == "" {
			return nil, errors.New("the " + kind + " scope name must not be empty")
		}
		if scope.Description == "" {
			return nil, errors.New("the " + kind + " scope description must not be empty")
		}
		if v := strs[i+2]; v != "-" && v != "" {
			scope.Values = strings.Split(v, "|")
			if slices.Contains(scope.Values, "") {
				return nil, errors.New("the " + scope.Name + " " + kind + " scope must not have empty " + values)
			}
		}
		scopes = append(scopes, scope)
	}
	return scopes, nil
}
