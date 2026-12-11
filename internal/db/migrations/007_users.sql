-- Användare för frontend-appen. Bara en argon2id-hash av lösenordet sparas.
CREATE TABLE users (
  id             INT UNSIGNED NOT NULL AUTO_INCREMENT,
  email          VARCHAR(254) NOT NULL,
  name           VARCHAR(100) NOT NULL DEFAULT '',
  password_hash  VARCHAR(255) NOT NULL,
  disabled       BOOLEAN      NOT NULL DEFAULT FALSE,
  created_at     DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  last_login_at  DATETIME(3)  NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uq_users_email (email)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- Inloggningar. Bara en SHA-256-hash av token sparas, precis som för API-nycklar.
CREATE TABLE user_sessions (
  id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  user_id       INT UNSIGNED    NOT NULL,
  token_hash    CHAR(64)        NOT NULL,
  user_agent    VARCHAR(255)    NOT NULL DEFAULT '',
  created_at    DATETIME(3)     NOT NULL,
  last_used_at  DATETIME(3)     NOT NULL,
  expires_at    DATETIME(3)     NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uq_user_sessions_token (token_hash),
  KEY ix_user_sessions_expires (expires_at),
  CONSTRAINT fk_user_sessions_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
