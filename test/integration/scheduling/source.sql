CREATE EXTENSION amcheck;
CREATE TABLE public.pgdrill_integration_probe (id integer PRIMARY KEY, payload text NOT NULL);
INSERT INTO public.pgdrill_integration_probe SELECT id, 'base-backup-row-' || id FROM generate_series(1, 100) AS id;
CHECKPOINT;
