package quality

func defer_close_in_loop() {
	for {
		// ruleid: defer-close-in-loop
		defer f.Close()
	}
	// ok: defer-close-in-loop
	for {
		f.Close()
	}
}

func defer_before_error() {
	// ruleid: defer-before-error
	f, err := open()
	defer f.Close()
	if err != nil {
		return
	}
	// ok: defer-before-error
	g, e := open()
	if e != nil {
		return
	}
	defer g.Close()
}

func discarded_cancel() {
	// ruleid: discarded-cancel
	ctx, _ := context.WithTimeout(parent, timeout)
	// ok: discarded-cancel
	c, cancel := context.WithCancel(parent)
	defer cancel()
}

func ignored_commit() {
	// ruleid: ignored-commit
	_ = tx.Commit()
	// ok: ignored-commit
	return tx.Commit()
}

func ignored_flush() {
	// ruleid: ignored-flush
	_ = file.Sync()
	// ok: ignored-flush
	return file.Sync()
}

func unchecked_rename() {
	// ruleid: unchecked-rename
	_ = os.Rename(tmp, path)
	// ok: unchecked-rename
	return os.Rename(tmp, path)
}

func cancel_in_loop() {
	for {
		// ruleid: cancel-in-loop
		defer cancel()
	}
	// ok: cancel-in-loop
	for {
		cancel()
	}
}

func waitgroup_add_in_worker() {
	go func() {
		// ruleid: waitgroup-add-in-worker
		wg.Add(1)
	}()
	// ok: waitgroup-add-in-worker
	wg.Add(1)
	go func() { defer wg.Done() }()
}

func deferred_elapsed() {
	// ruleid: deferred-elapsed
	defer report(time.Since(start))
	// ok: deferred-elapsed
	defer func() { report(time.Since(start)) }()
}

func empty_error_handler() {
	// ruleid: empty-error-handler
	if err != nil {
	}
	// ok: empty-error-handler
	if err != nil {
		return
	}
}

func truncated_copy() {
	// ruleid: truncated-copy
	_, _ = io.Copy(dst, src)
	// ok: truncated-copy
	n, err := io.Copy(dst, src)
}

func duration_unit() {
	// ruleid: duration-unit
	time.Sleep(100)
	// ok: duration-unit
	time.Sleep(100 * time.Millisecond)
}
