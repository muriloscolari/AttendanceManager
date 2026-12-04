-- Production databases created by the legacy Flask schema kept some foreign
-- keys as NO ACTION, so deleting a party with guests or collaborators failed.
-- Recreate them with ON DELETE CASCADE. DROP + ADD is idempotent.
ALTER TABLE guest DROP CONSTRAINT IF EXISTS guest_party_id_fkey;
ALTER TABLE guest ADD CONSTRAINT guest_party_id_fkey
    FOREIGN KEY (party_id) REFERENCES party(id) ON DELETE CASCADE;

ALTER TABLE party_collaborators DROP CONSTRAINT IF EXISTS party_collaborators_party_id_fkey;
ALTER TABLE party_collaborators ADD CONSTRAINT party_collaborators_party_id_fkey
    FOREIGN KEY (party_id) REFERENCES party(id) ON DELETE CASCADE;

ALTER TABLE party DROP CONSTRAINT IF EXISTS party_user_id_fkey;
ALTER TABLE party ADD CONSTRAINT party_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES "user"(id) ON DELETE CASCADE;

ALTER TABLE party_collaborators DROP CONSTRAINT IF EXISTS party_collaborators_user_id_fkey;
ALTER TABLE party_collaborators ADD CONSTRAINT party_collaborators_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES "user"(id) ON DELETE CASCADE;
