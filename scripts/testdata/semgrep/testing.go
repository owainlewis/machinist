package quality

func fixed_sleep() {
	// ruleid: fixed-sleep
	time.Sleep(time.Second)
	// ok: fixed-sleep
	for !ready() {
		time.Sleep(time.Millisecond)
	}
}

func test_fatal_in_worker() {
	go func() {
		// ruleid: test-fatal-in-worker
		t.Fatal(err)
	}()
	// ok: test-fatal-in-worker
	go func() { t.Error(err) }()
}

func skip_without_reason() {
	// ruleid: skip-without-reason
	t.Skip()
	// ok: skip-without-reason
	t.Skip("requires docker")
}

func silent_short_test() {
	// ruleid: silent-short-test
	if testing.Short() {
		return
	}
	// ok: silent-short-test
	if testing.Short() {
		t.Skip("integration")
	}
}

func ignored_test_error() {
	// ruleid: ignored-test-error
	_ = errors.Is(err, io.EOF)
	// ok: ignored-test-error
	if !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}
