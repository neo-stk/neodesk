package users

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/openapi"
)

// The API document allows exactly the actions the security events show.
func TestSecurityEventsFollowTheAPIDocument(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas struct {
				AccountSecurityEvents struct {
					Properties struct {
						Events struct {
							Items struct {
								Properties struct {
									Action struct{ Enum []string }
								}
							}
						}
					}
				}
			}
		}
	}
	if err := json.Unmarshal(openapi.Raw(), &doc); err != nil {
		t.Fatal(err)
	}
	documented := doc.Components.Schemas.AccountSecurityEvents.Properties.Events.Items.Properties.Action.Enum
	var shown []string
	for _, e := range securityEvents {
		shown = append(shown, e.action)
	}
	slices.Sort(documented)
	slices.Sort(shown)
	if !slices.Equal(documented, shown) {
		t.Errorf("the document allows %q, the list shows %q", documented, shown)
	}
}
