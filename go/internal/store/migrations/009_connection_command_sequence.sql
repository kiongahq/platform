-- Kafka does not keep the order of commands over several partitions, so each
-- command for a connection carries its place in the outbox. The database adds
-- it, not the gateway: during an upgrade gateways of two releases save and send
-- commands, and a newer command without a number would count as an old one.
-- A command that was saved before this trigger has no number, whichever gateway
-- sends it, and is older than every command that has one.
-- A numbered command also has a kind of its own. A worker of an earlier release
-- knows neither the number nor a removal: it would write a removed connection
-- back and report success. It refuses this kind, so the command waits for a
-- worker that can order it.
CREATE OR REPLACE FUNCTION outbox_number_command() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.payload := NEW.payload || jsonb_build_object('sequence', NEW.sequence, 'kind', 'connection_command');
    RETURN NEW;
END
$$;

-- Migrations run at every start. Creating the trigger waits for the changes
-- that are being saved, so do it once.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = 'outbox_events'::regclass AND tgname = 'outbox_number_command') THEN
        CREATE TRIGGER outbox_number_command BEFORE INSERT ON outbox_events
            FOR EACH ROW WHEN (NEW.topic = 'kionga.connection.commands')
            EXECUTE FUNCTION outbox_number_command();
    END IF;
END
$$;
