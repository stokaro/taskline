-- Store the shape of the installed schema independently of the DDL
-- checksum. Use fully described objects, never OIDs or physical order.
WITH objects(item) AS (
    SELECT jsonb_build_array('column', c.relname, a.attnum, a.attname,
               format_type(a.atttypid, a.atttypmod), a.attnotnull, a.attidentity,
               a.attgenerated, coll.collname, pg_get_expr(d.adbin, d.adrelid))
      FROM pg_class c JOIN pg_attribute a ON a.attrelid=c.oid
      LEFT JOIN pg_attrdef d ON d.adrelid=c.oid AND d.adnum=a.attnum
      LEFT JOIN pg_collation coll ON coll.oid=a.attcollation
     WHERE c.relnamespace='taskline'::regnamespace AND c.relkind IN ('r','v')
       AND a.attnum>0 AND NOT a.attisdropped
    UNION ALL
    SELECT jsonb_build_array('constraint', conrelid::regclass::text, conname, convalidated,
                             pg_get_constraintdef(oid, true))
      FROM pg_constraint WHERE connamespace='taskline'::regnamespace
    UNION ALL
    SELECT jsonb_build_array('index', pg_get_indexdef(i.indexrelid), i.indisvalid, i.indisready)
      FROM pg_index i JOIN pg_class c ON c.oid=i.indrelid
     WHERE c.relnamespace='taskline'::regnamespace
    UNION ALL
    SELECT jsonb_build_array('trigger', pg_get_triggerdef(t.oid), t.tgenabled)
      FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid
     WHERE c.relnamespace='taskline'::regnamespace AND NOT t.tgisinternal
    UNION ALL
    SELECT jsonb_build_array('function', pg_get_functiondef(oid))
      FROM pg_proc WHERE pronamespace='taskline'::regnamespace
    UNION ALL
    SELECT jsonb_build_array('view', relname, pg_get_viewdef(oid))
      FROM pg_class WHERE relnamespace='taskline'::regnamespace AND relkind='v'
)
SELECT encode(sha256(convert_to(jsonb_agg(item ORDER BY item::text COLLATE "C")::text, 'UTF8')), 'hex')
  FROM objects
