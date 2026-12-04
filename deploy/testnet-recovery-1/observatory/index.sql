-- Autocommit only. Avoid building a missing index under the Explorer startup transaction.
\set ON_ERROR_STOP on
SET lock_timeout = '3s';
SET statement_timeout = '10min';
DO $$
BEGIN
    IF current_database() <> 'explorer_recovery_1' OR
       (SELECT value FROM public.meta WHERE key='chain_id') IS DISTINCT FROM '743c9132822e62ea'
    THEN RAISE EXCEPTION 'wrong recovery database'; END IF;
END $$;
\if :{?verify_only}
\else
CREATE INDEX CONCURRENTLY IF NOT EXISTS shares_main_time ON public.shares ("time") WHERE on_main;
\endif
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_index
        WHERE indexrelid='public.shares_main_time'::regclass
          AND indisvalid AND indisready AND indrelid='public.shares'::regclass
          AND pg_get_indexdef(indexrelid)='CREATE INDEX shares_main_time ON public.shares USING btree ("time") WHERE on_main')
    THEN RAISE EXCEPTION 'unexpected or incomplete index, stop for review'; END IF;
END $$;
