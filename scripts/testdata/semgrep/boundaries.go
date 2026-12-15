package quality

func timeout_precision() {
	// ruleid: timeout-precision
	millis := idleTimeout.Milliseconds()
	// ok: timeout-precision
	millis := elapsed.Milliseconds()
}

func progress_fragment() {
	// ruleid: progress-fragment
	text := p.partial + string(data)
	// ok: progress-fragment
	buf := append(p.partial, data...)
}

func detached_scorer_completion() {
	if skipReason != "" {
		// ruleid: detached-scorer-completion
		store.CompleteScorerObservation(ctx, result)
	}
	// ok: detached-scorer-completion
	if skipReason != "" {
		store.CompleteScorerObservation(writeCtx, result)
	}
}

func unbounded_log_line() {
	// ruleid: unbounded-log-line
	data, err := reader.ReadBytes('\n')
	// ok: unbounded-log-line
	data, err = reader.ReadSlice('\n')
}

func unbounded_stderr() {
	var output bytes.Buffer
	// ruleid: unbounded-stderr
	cmd.Stderr = &output
	// ok: unbounded-stderr
	cmd.Stderr = &capped
}

func wrapped_server_close() {
	// ruleid: wrapped-server-close
	if err == http.ErrServerClosed {
		return
	}
	// ok: wrapped-server-close
	if errors.Is(err, http.ErrServerClosed) {
		return
	}
}

func transaction_bypass() {
	tx, err := db.BeginTx(ctx, nil)
	// ruleid: transaction-bypass
	db.ExecContext(ctx, stmt)
	// ok: transaction-bypass
	tx.ExecContext(ctx, stmt)
}

func rows_error() {
	// ruleid: rows-error
	for rows.Next() {
		read()
	}
	return results, nil
	// ok: rows-error
	for rows.Next() {
		read()
	}
	return results, rows.Err()
}

func unchecked_error_overwrite() {
	// ruleid: unchecked-error-overwrite
	err = save()
	err = closeFile()
	check(err)
	// ok: unchecked-error-overwrite
	err = save()
	if err != nil {
		return
	}
	err = closeFile()
}

func error_equality() {
	// ruleid: error-equality
	if err == context.Canceled {
		return
	}
	// ok: error-equality
	if errors.Is(err, context.Canceled) {
		return
	}
}

func wrong_read_order() {
	// ruleid: wrong-read-order
	n, err := r.Read(buf)
	if err != nil {
		return err
	}
	// ok: wrong-read-order
	n, err := r.Read(buf)
	consume(buf[:n])
	if err != nil {
		return err
	}
}

func fatal_bypasses_cleanup() {
	// ruleid: fatal-bypasses-cleanup
	log.Fatal(err)
	// ok: fatal-bypasses-cleanup
	return err
}

func lost_error_chain() {
	// ruleid: lost-error-chain
	return fmt.Errorf("load: %v", err)
	// ok: lost-error-chain
	return fmt.Errorf("load: %w", err)
}

func deferred_nil_body() {
	// ruleid: deferred-nil-body
	r, err := client.Do(req)
	defer r.Body.Close()
	if err != nil {
		return
	}
	// ok: deferred-nil-body
	res, e := client.Do(req)
	if e != nil {
		return
	}
	defer res.Body.Close()
}

func response_status_order() {
	// ruleid: response-status-order
	json.NewEncoder(w).Encode(data)
	w.WriteHeader(400)
	// ok: response-status-order
	w.WriteHeader(400)
	json.NewEncoder(w).Encode(data)
}

func conditional_on_optional() {
	// ruleid: conditional-on-optional
	return parseTime(v).UTC()
	// ok: conditional-on-optional
	return parseTimeOrZero(s).UTC()
}

func unbounded_transport() {
	// ruleid: unbounded-transport
	c := &http.Client{}
	// ok: unbounded-transport
	c := &http.Client{Timeout: timeout}
}

func lost_exit_status() {
	// ruleid: lost-exit-status
	_ = cmd.Wait()
	// ok: lost-exit-status
	return cmd.Wait()
}

func deadline_addition() {
	// ruleid: deadline-addition
	context.WithTimeout(ctx, timeout+setupAllowance)
	// ok: deadline-addition
	context.WithTimeout(ctx, checkedTimeout)
}

func duration_seconds_floor() {
	// ruleid: duration-seconds-floor
	deadline := int64(duration.Seconds())
	// ok: duration-seconds-floor
	deadline := int64(math.Ceil(duration.Seconds()))
}

func contextless_command() {
	// ruleid: contextless-command
	cmd := exec.Command("git", "version")
	// ok: contextless-command
	cmd := exec.CommandContext(ctx, "git", "version")
}

func shared_file_mode() {
	// ruleid: shared-file-mode
	os.WriteFile(path, body, 0644)
	// ok: shared-file-mode
	os.WriteFile(path, body, 0600)
}

func close_before_request_check() {
	// ruleid: close-before-request-check
	r, err := http.Get(url)
	defer r.Body.Close()
	// ok: close-before-request-check
	resp, e := http.Get(url)
	if e != nil {
		return
	}
	defer resp.Body.Close()
}

func stale_timer() {
	// ruleid: stale-timer
	for t := range time.Tick(interval) {
		work(t)
	}
	// ok: stale-timer
	for t := range ticker.C {
		work(t)
	}
}
