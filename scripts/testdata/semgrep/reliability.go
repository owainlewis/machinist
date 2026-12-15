package quality

func nullable_time() {
	// ruleid: nullable-time
	v := *parseTime(row)
	// ok: nullable-time
	if t := parseTime(row); t != nil {
		use(*t)
	}
}

func atomic_exchange() {
	// ruleid: atomic-exchange
	os.WriteFile(filepath.Join(dir, "result.json"), data, 0600)
	// ok: atomic-exchange
	writeFileAtomic(filepath.Join(dir, "result.json"), data)
}

func bounded_control_read() {
	// ruleid: bounded-control-read
	os.ReadFile(filepath.Join(dir, "request.json"))
	// ok: bounded-control-read
	readRequest(dir)
}

func fixed_temp_name() {
	// ruleid: fixed-temp-name
	os.WriteFile(path+".tmp", data, 0600)
	// ok: fixed-temp-name
	os.CreateTemp(dir, "cursor-*")
}

func engine_log_write() {
	// ruleid: engine-log-write
	fmt.Fprintf(e.Log, "hello")
	// ok: engine-log-write
	e.logf("hello")
}

func unknown_cost() {
	// ruleid: unknown-cost
	type result struct {
		Cost float64 `json:"total_cost_usd"`
	}
	// ok: unknown-cost
	type report struct {
		Cost *float64 `json:"total_cost_usd"`
	}
}

func shared_path_append() {
	// ruleid: shared-path-append
	nextPath := append(path, item)
	// ok: shared-path-append
	nextPath := slices.Concat(path, []string{item})
}

func unchecked_event_write() {
	// ruleid: unchecked-event-write
	_ = log.append("step.started", "", "")
	// ok: unchecked-event-write
	if err := log.append("step.started", "", ""); err != nil {
		return
	}
}

func ignored_store_write() {
	// ruleid: ignored-store-write
	_ = s.store.Save(ctx)
	// ok: ignored-store-write
	return s.store.Save(ctx)
}

func byte_truncated_text() {
	// ruleid: byte-truncated-text
	return text[:maxBytes]
	// ok: byte-truncated-text
	return strings.ToValidUTF8(text[:maxBytes], "")
}

func default_http_client() {
	// ruleid: default-http-client
	client := http.DefaultClient
	// ok: default-http-client
	client := &http.Client{Timeout: time.Minute}
}

func detached_operation() {
	// ruleid: detached-operation
	run(context.WithoutCancel(ctx))
	// ok: detached-operation
	context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
}

func ignored_deadline() {
	// ruleid: ignored-deadline
	_ = conn.SetDeadline(deadline)
	// ok: ignored-deadline
	return conn.SetDeadline(deadline)
}

func unbounded_response() {
	// ruleid: unbounded-response
	io.ReadAll(resp.Body)
	// ok: unbounded-response
	io.ReadAll(io.LimitReader(resp.Body, 100))
}
