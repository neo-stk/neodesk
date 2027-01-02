//go:build wazuhtesthooks

package wazuh

import (
	"context"

	"github.com/neo-stk/neodesk/neodesk-server/console/wazuh/pack"
)

// SetPackSource replaces how the installer builds the pack for a base,
// and the pack files the API role names, for live tests that need a
// broken pack or one with lists; nil goes back to the shipped pack. Only
// in builds with the tag wazuhtesthooks: a server never has it.
func (s *Service) SetPackSource(fn func(base int) (*pack.Pack, error)) {
	s.setPackSource(fn)
	if fn == nil {
		rolePackHook = nil
		return
	}
	rolePackHook = func() map[FileKind][]string {
		p, err := fn(pack.DefaultBase)
		if err != nil {
			return packFileNames()
		}
		out := map[FileKind][]string{}
		for _, f := range p.Files {
			if k, ok := fileKindOfDir(f.Dir); ok {
				out[k] = append(out[k], f.Name)
			}
		}
		return out
	}
}

// StopRunsAt has the next runs stop at a point as NeoDesk's end would
// (snapshot, between_writes, written, reloaded, restoring); "" lets them
// run. The live test uses it for a run the recovery job puts back.
func (s *Service) StopRunsAt(point string) { s.crashAt = point }

// ExpirePackLease lets the lease of a stopped run run out at once.
func (s *Service) ExpirePackLease(ctx context.Context) error {
	_, err := s.o.DB.Exec(ctx, `UPDATE wazuh_pack_lease SET until_ms = 0`)
	return err
}
