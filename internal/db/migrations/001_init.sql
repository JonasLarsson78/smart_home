-- Uttag (Tuya smart plugs)
CREATE TABLE plugs (
  id          INT UNSIGNED NOT NULL AUTO_INCREMENT,
  name        VARCHAR(100) NOT NULL,
  device_id   VARCHAR(64)  NOT NULL,
  local_key   VARCHAR(64)  NOT NULL,
  ip          VARCHAR(45)  NOT NULL DEFAULT '',
  version     VARCHAR(8)   NOT NULL DEFAULT '3.3',
  created_at  DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  updated_at  DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id),
  UNIQUE KEY uq_plugs_device_id (device_id),
  UNIQUE KEY uq_plugs_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- API-klienter. Bara SHA-256-hashen av nyckeln sparas.
CREATE TABLE api_clients (
  id            VARCHAR(16)  NOT NULL,
  name          VARCHAR(100) NOT NULL,
  key_hash      CHAR(64)     NOT NULL,
  revoked       BOOLEAN      NOT NULL DEFAULT FALSE,
  created_at    DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  last_used_at  DATETIME(3)  NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uq_api_clients_key_hash (key_hash)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- Händelselogg: varje på/av/växla, vem/vad som gjorde det och hur det gick.
CREATE TABLE plug_events (
  id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  plug_id      INT UNSIGNED    NOT NULL,
  action       VARCHAR(16)     NOT NULL,          -- on | off | toggle
  source       VARCHAR(16)     NOT NULL,          -- api | schedule | timer
  client_id    VARCHAR(16)     NULL,
  client_name  VARCHAR(100)    NULL,
  success      BOOLEAN         NOT NULL,
  is_on        BOOLEAN         NULL,              -- läget efteråt
  error        VARCHAR(500)    NULL,
  created_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id),
  KEY ix_plug_events_plug_time (plug_id, created_at),
  CONSTRAINT fk_plug_events_plug FOREIGN KEY (plug_id) REFERENCES plugs (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- Statushistorik: API:t frågar uttagen med jämna mellanrum.
CREATE TABLE plug_status (
  id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  plug_id     INT UNSIGNED    NOT NULL,
  online      BOOLEAN         NOT NULL,
  is_on       BOOLEAN         NULL,
  power_w     DECIMAL(8,1)    NULL,
  voltage_v   DECIMAL(6,1)    NULL,
  current_ma  DECIMAL(8,0)    NULL,
  created_at  DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id),
  KEY ix_plug_status_plug_time (plug_id, created_at),
  KEY ix_plug_status_time (created_at),
  CONSTRAINT fk_plug_status_plug FOREIGN KEY (plug_id) REFERENCES plugs (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- Återkommande scheman, t.ex. "på 07:00 måndag–fredag".
CREATE TABLE schedules (
  id             INT UNSIGNED     NOT NULL AUTO_INCREMENT,
  plug_id        INT UNSIGNED     NOT NULL,
  action         VARCHAR(16)      NOT NULL,       -- on | off | toggle
  time_of_day    CHAR(5)          NOT NULL,       -- "HH:MM" lokal tid
  weekdays       TINYINT UNSIGNED NOT NULL DEFAULT 127, -- bit 0 = måndag … bit 6 = söndag
  enabled        BOOLEAN          NOT NULL DEFAULT TRUE,
  last_run_date  CHAR(10)         NULL,           -- "YYYY-MM-DD" lokal tid
  created_at     DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id),
  KEY ix_schedules_plug (plug_id),
  CONSTRAINT fk_schedules_plug FOREIGN KEY (plug_id) REFERENCES plugs (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- Engångstimers, t.ex. "stäng av om 2 timmar".
CREATE TABLE timers (
  id          INT UNSIGNED NOT NULL AUTO_INCREMENT,
  plug_id     INT UNSIGNED NOT NULL,
  action      VARCHAR(16)  NOT NULL,
  run_at      DATETIME(3)  NOT NULL,
  done        BOOLEAN      NOT NULL DEFAULT FALSE,
  created_at  DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id),
  KEY ix_timers_due (done, run_at),
  CONSTRAINT fk_timers_plug FOREIGN KEY (plug_id) REFERENCES plugs (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
