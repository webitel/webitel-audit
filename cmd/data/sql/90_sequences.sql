-- Id sequences
SELECT setval(pg_get_serial_sequence('audit.scorecard', 'id'),
              greatest((SELECT max(id) FROM audit.scorecard),
                       pg_sequence_last_value('call_center.cc_audit_form_id_seq'::regclass),
                       pg_sequence_last_value(pg_get_serial_sequence('audit.scorecard', 'id')::regclass)))
       AS scorecard_id_sequence,
       setval(pg_get_serial_sequence('audit.rating', 'id'),
              greatest((SELECT max(id) FROM audit.rating),
                       pg_sequence_last_value('call_center.cc_audit_rate_id_seq'::regclass),
                       pg_sequence_last_value(pg_get_serial_sequence('audit.rating', 'id')::regclass)))
       AS rating_id_sequence;
