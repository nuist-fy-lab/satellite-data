-- The original logical schema is exposed, including all fields and all rows.
CREATE OR REPLACE VIEW official_slots AS
SELECT k.product_key, k.slot_ts, k.granule_id,
       s.asset_count, s.total_size, s.representative_filename, s.refreshed_at
FROM pg_official_slot_details s
JOIN pg_official_granule_keys k ON k.id = s.granule_key;

CREATE OR REPLACE VIEW official_assets AS
SELECT k.product_key, k.slot_ts, k.granule_id, a.filename,
       (COALESCE(p.prefix, '') || COALESCE(a.url_suffix, a.filename)) AS url,
       a.size, a.etag, a.media_type
FROM pg_official_asset_details a
JOIN pg_official_granule_keys k ON k.id = a.granule_key
LEFT JOIN pg_official_url_prefixes p ON p.id = a.url_prefix_id;
