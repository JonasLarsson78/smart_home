-- Namnet Alexa känner igen gruppen på, på engelska ("office" för Kontor). NULL = gruppens namn.
ALTER TABLE plug_groups
  ADD COLUMN alexa_name VARCHAR(100) NULL AFTER icon_color,
  ADD UNIQUE KEY uq_plug_groups_alexa_name (alexa_name);
