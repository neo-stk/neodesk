package registration

import (
	"context"
	"errors"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jobs"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/registrations"
)

// keptEvery is how often ApplyKept looks for devices that appeared.
const keptEvery = 15 * time.Second

// StartKept adds the job that gives approved devices their name and tags
// once they appear (ApplyKept).
func StartKept(d *kit.Deps) {
	if d.Jobs == nil {
		return
	}
	d.Jobs.Add("approved names", func(ctx context.Context) {
		tick := time.NewTicker(keptEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			if !d.Held(kit.LeaseApprovedNames) {
				continue
			}
			err := ApplyKept(ctx, d)
			if ctx.Err() != nil {
				return
			}
			jobs.Ran(ctx, err)
			if err != nil {
				d.Log.Error("Name and tags of approved devices:", err)
			}
		}
	})
}

// ApplyKept gives the devices whose registration was approved before the
// server knew them the name and the tags of the approval. What can't be
// saved, and what is for a device that has not appeared, stays for the
// next run.
func ApplyKept(ctx context.Context, d *kit.Deps) error {
	regs := registrations.New(d.Store, d.GoAPI)
	kept, err := regs.KeptFields(ctx)
	if err != nil {
		return err
	}
	var failed error
	for _, k := range kept {
		device := d.Backend.GetDeviceByID(ctx, k.DeviceID, false)
		if device == nil {
			continue
		}
		if parts := applyFields(ctx, d, device, k.DeviceID, k.Fields); len(parts) > 0 {
			failed = errors.Join(failed, errors.New(unassignedMessage(parts)+": "+k.DeviceID))
			continue
		}
		failed = errors.Join(failed, regs.DropKept(ctx, k))
	}
	return failed
}

// applyFields gives a device the server knows the display name (also as
// its note) and the tags, and returns the names of the parts that could
// not be saved. Without f.Replace what the device has already stays.
func applyFields(ctx context.Context, d *kit.Deps, device *goapi.Object, deviceID string, f registrations.Fields) (failed []string) {
	if f.DisplayName != "" {
		fields := goapi.NewObject()
		for _, key := range []string{"note", "display_name"} {
			if f.Replace || !goapi.Truthy(device.Get(key)) {
				fields.Set(key, f.DisplayName)
			}
		}
		if fields.Len() > 0 && !d.GoAPI.UpdatePeer(ctx, deviceID, fields).Bool("success") {
			failed = append(failed, "name")
		}
	}
	if has, _ := device.Get("tags").([]any); len(f.Tags) > 0 && (f.Replace || len(has) == 0) {
		if !d.GoAPI.SetPeerTags(ctx, deviceID, f.Tags).Bool("success") {
			failed = append(failed, "tags")
		}
	}
	return failed
}
