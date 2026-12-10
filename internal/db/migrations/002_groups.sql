-- Grupper av uttag, t.ex. ett rum. ("groups" är ett reserverat ord i MySQL 8.)
CREATE TABLE plug_groups (
  id          INT UNSIGNED NOT NULL AUTO_INCREMENT,
  name        VARCHAR(100) NOT NULL,
  created_at  DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id),
  UNIQUE KEY uq_plug_groups_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- Vilka uttag som ingår i vilken grupp. Ett uttag kan vara med i flera grupper.
CREATE TABLE plug_group_members (
  group_id  INT UNSIGNED NOT NULL,
  plug_id   INT UNSIGNED NOT NULL,
  PRIMARY KEY (group_id, plug_id),
  KEY ix_plug_group_members_plug (plug_id),
  CONSTRAINT fk_pgm_group FOREIGN KEY (group_id) REFERENCES plug_groups (id) ON DELETE CASCADE,
  CONSTRAINT fk_pgm_plug  FOREIGN KEY (plug_id)  REFERENCES plugs (id)       ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- Händelser som gjordes via en grupp får gruppens id.
ALTER TABLE plug_events
  ADD COLUMN group_id INT UNSIGNED NULL AFTER client_name,
  ADD KEY ix_plug_events_group_time (group_id, created_at),
  ADD CONSTRAINT fk_plug_events_group FOREIGN KEY (group_id) REFERENCES plug_groups (id) ON DELETE SET NULL;
