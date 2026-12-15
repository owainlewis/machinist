function async_for_each() {
  // ruleid: async-for-each
  items.forEach(async x => { await save(x); });
  // ok: async-for-each
  items.forEach(x => save(x)); return Promise.all(items.map(async x => save(x)));
}

function async_effect() {
  // ruleid: async-effect
  useEffect(async () => { await load(); }, []);
  // ok: async-effect
  useEffect(() => { load(); }, []);
}

function timestamp_or_now() {
  // ruleid: timestamp-or-now
  const t = Date.parse(value) || Date.now();
  // ok: timestamp-or-now
  const t = Number.isFinite(parsed) ? parsed : Date.now();
}

function array_sort_in_render() {
  // ruleid: array-sort-in-render
  props.jobs.sort(compare);
  // ok: array-sort-in-render
  [...props.jobs].sort(compare);
}

function floating_fetch_json() {
  // ruleid: floating-fetch-json
  return response.json().items;
  // ok: floating-fetch-json
  response.json().catch(report); return (await response.json()).items;
}

function overlapping_refresh() {
  // ruleid: overlapping-refresh
  const timer = window.setInterval(refresh,1000);
  window.addEventListener("focus",refresh);
  // ok: overlapping-refresh
  window.setInterval(tick,1000); window.addEventListener("focus",other);
}

function one_way_mounted_flag() {
  // ruleid: one-way-mounted-flag
  useEffect(() => () => { mounted.current = false; }, []);
  // ok: one-way-mounted-flag
  useEffect(() => { mounted.current=true; return () => { mounted.current=false; }; }, []);
}

function interval_async() {
  // ruleid: interval-async
  window.setInterval(async () => { await load(); },1000);
  // ok: interval-async
  window.setInterval(tick,1000);
}

function or_default_count() {
  // ruleid: or-default-count
  return stats.slots || 1;
  // ok: or-default-count
  return stats.slots ?? 1;
}

function utc_day_shift() {
  // ruleid: utc-day-shift
  return new Date(day).toLocaleDateString();
  // ok: utc-day-shift
  return new Date(day).toLocaleDateString("en",{timeZone:"UTC"});
}

function promise_array() {
  async function saveAll(){
  // ruleid: promise-array
  return await items.map(save);
  }
  // ok: promise-array
  async function done(){ return await Promise.all(items.map(save)); }
}

function fetch_before_status() {
  async function load(){
  // ruleid: fetch-before-status
  const r = await fetch(path);
  return r.json();
  }
  // ok: fetch-before-status
  async function get(){ const r = await fetch(path); if(!r.ok) throw Error(); return r.json(); }
}
