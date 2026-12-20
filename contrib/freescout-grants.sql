-- ajuda's narrow grant on FreeScout's database, run once FreeScout has installed its tables:
--   docker compose exec -T postgres psql -U postgres -d freescout -f /freescout-grants.sql
-- ajuda keeps each team member's FreeScout role in step with the team list and stops FreeScout's
-- own e-mails to them (ajuda sends the notices). Nothing else on FreeScout's database.
GRANT USAGE ON SCHEMA public TO ajuda_fs;
GRANT SELECT (id, role), UPDATE (role) ON users TO ajuda_fs;
GRANT SELECT (user_id), DELETE ON subscriptions TO ajuda_fs;
