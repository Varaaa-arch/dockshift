package repository

import (
	"context"
	"database/sql"
)

type EnvVar struct {
	ID             string
	ProjectID      string
	KeyName        string
	ValueEncrypted string
	IsSecret       bool
}

type EnvVarRepository struct {
	db DBTX
}

func NewEnvVarRepository(db *sql.DB) *EnvVarRepository {
	return &EnvVarRepository{db: db}
}

// WithTx returns a repository bound to the supplied transaction so
// callers can combine environment variable reads with task claiming.
func (r *EnvVarRepository) WithTx(tx *sql.Tx) *EnvVarRepository {
	return &EnvVarRepository{db: tx}
}

func (r *EnvVarRepository) Create(
	ctx context.Context,
	envVar EnvVar,
) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO env_vars (
			id,
			project_id,
			key_name,
			value_encrypted,
			is_secret
		)
		VALUES (?, ?, ?, ?, ?)
	`,
		envVar.ID,
		envVar.ProjectID,
		envVar.KeyName,
		envVar.ValueEncrypted,
		envVar.IsSecret,
	)

	return err
}

func (r *EnvVarRepository) FindByID(
	ctx context.Context,
	id string,
) (*EnvVar, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT
			id,
			project_id,
			key_name,
			value_encrypted,
			is_secret
		FROM env_vars
		WHERE id = ?
	`, id)

	return scanEnvVar(row)
}

func (r *EnvVarRepository) FindByProjectAndKey(
	ctx context.Context,
	projectID string,
	keyName string,
) (*EnvVar, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT
			id,
			project_id,
			key_name,
			value_encrypted,
			is_secret
		FROM env_vars
		WHERE project_id = ?
		AND key_name = ?
	`, projectID, keyName)

	return scanEnvVar(row)
}

func (r *EnvVarRepository) ListByProjectID(
	ctx context.Context,
	projectID string,
) ([]EnvVar, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT
			id,
			project_id,
			key_name,
			value_encrypted,
			is_secret
		FROM env_vars
		WHERE project_id = ?
		ORDER BY key_name ASC
	`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	envVars := make([]EnvVar, 0)

	for rows.Next() {
		envVar, err := scanEnvVar(rows)
		if err != nil {
			return nil, err
		}

		envVars = append(envVars, *envVar)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return envVars, nil
}

func (r *EnvVarRepository) Delete(
	ctx context.Context,
	id string,
) error {
	result, err := r.db.ExecContext(ctx, `
		DELETE FROM env_vars
		WHERE id = ?
	`, id)
	if err != nil {
		return err
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}

	if affected == 0 {
		return sql.ErrNoRows
	}

	return nil
}

func scanEnvVar(row interface {
	Scan(dest ...any) error
}) (*EnvVar, error) {
	var envVar EnvVar

	err := row.Scan(
		&envVar.ID,
		&envVar.ProjectID,
		&envVar.KeyName,
		&envVar.ValueEncrypted,
		&envVar.IsSecret,
	)
	if err != nil {
		return nil, err
	}

	return &envVar, nil
}
