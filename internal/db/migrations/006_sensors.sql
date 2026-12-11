-- Sensorer (t.ex. termometrar) från Tuya-appen. De läses via Tuya-molnet,
-- eftersom batterisensorer sover och inte svarar i det lokala nätverket.
CREATE TABLE sensors (
  id          INT UNSIGNED NOT NULL AUTO_INCREMENT,
  name        VARCHAR(100) NOT NULL,
  app_name    VARCHAR(100) NULL,
  device_id   VARCHAR(64)  NOT NULL,
  category    VARCHAR(16)  NOT NULL,
  product     VARCHAR(100) NOT NULL DEFAULT '',
  scales      VARCHAR(500) NOT NULL DEFAULT '{}', -- decimaler per värde, t.ex. {"va_temperature":1}
  created_at  DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  updated_at  DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id),
  UNIQUE KEY uq_sensors_device_id (device_id),
  UNIQUE KEY uq_sensors_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE sensor_readings (
  id             BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  sensor_id      INT UNSIGNED    NOT NULL,
  online         BOOLEAN         NOT NULL,
  temperature_c  DECIMAL(5,1)    NULL,
  humidity_pct   DECIMAL(5,1)    NULL,
  battery        VARCHAR(16)     NULL,  -- low/middle/high eller procent
  created_at     DATETIME(3)     NOT NULL,
  PRIMARY KEY (id),
  KEY ix_sensor_readings_sensor_time (sensor_id, created_at),
  KEY ix_sensor_readings_time (created_at),
  CONSTRAINT fk_sensor_readings_sensor FOREIGN KEY (sensor_id) REFERENCES sensors (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
