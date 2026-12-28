package media

import "context"

// Recover is called only at startup while the exclusive data-directory lock is held.
func (s *Service) Recover(ctx context.Context) error { return s.reconcile(ctx, true) }

// RetryDeletes never touches uploading rows: those may belong to live requests.
func (s *Service) RetryDeletes(ctx context.Context) error { return s.reconcile(ctx, false) }
func (s *Service) reconcile(ctx context.Context, startup bool) error {
	after := ""
	if !startup {
		s.retryMu.Lock()
		defer s.retryMu.Unlock()
		after = s.retryAfter
	}
	for {
		query := "SELECT id,state FROM media WHERE state='deleting' AND id>? ORDER BY id LIMIT 100"
		if startup {
			query = "SELECT id,state FROM media WHERE state IN ('uploading','deleting') AND id>? ORDER BY id LIMIT 100"
		}
		rows, err := s.db.QueryContext(ctx, query, after)
		if err != nil {
			return err
		}
		type item struct{ id, state string }
		batch := []item{}
		for rows.Next() {
			var x item
			if err = rows.Scan(&x.id, &x.state); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, x)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, x := range batch {
			if err = ctx.Err(); err != nil {
				return err
			}
			_ = s.cleanup(ctx, x.id, x.state)
			after = x.id
		}
		if !startup {
			s.retryAfter = after
			if len(batch) < 100 {
				s.retryAfter = ""
			}
		}
		if len(batch) < 100 || !startup {
			return nil
		}
	}
}
