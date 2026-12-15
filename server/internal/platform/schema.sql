-- 用户和媒体记录由 MySQL 管理。上传会话与分析中间结果由 Redis 管理。
CREATE TABLE IF NOT EXISTS users (
    id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
    username VARCHAR(100) NOT NULL UNIQUE,
    password VARCHAR(255) NOT NULL,
    nickname VARCHAR(100) NOT NULL,
    avatar VARCHAR(2048),
    role VARCHAR(20) NOT NULL DEFAULT 'USER'
) DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS media_files (
    id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
    user_id BIGINT,
    filename VARCHAR(255) NOT NULL,
    status VARCHAR(32) NOT NULL,
    file_path VARCHAR(1024) NOT NULL,
    ai_summary LONGTEXT,
    transcript_text LONGTEXT,
    cover_url VARCHAR(2048),
    upload_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    INDEX media_files_user_id (user_id, id)
) DEFAULT CHARSET=utf8mb4;

-- 每个账号仅保存一套个人总结配置，平台密钥不写入此表。
CREATE TABLE IF NOT EXISTS user_model_settings (
 user_id BIGINT PRIMARY KEY,
 base_url VARCHAR(2048) NOT NULL,
 model_name VARCHAR(256) NOT NULL,
 secret BLOB NOT NULL,
 FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
) DEFAULT CHARSET=utf8mb4;

-- 快照在提交时固定本次使用的总结服务，队列仅传任务标识。
CREATE TABLE IF NOT EXISTS model_task_snapshots (
 id CHAR(32) PRIMARY KEY,
 owner_id BIGINT NOT NULL,
 secret BLOB NOT NULL,
 expires_at DATETIME NOT NULL,
 INDEX (expires_at)
) DEFAULT CHARSET=utf8mb4;

-- 完整句级转写作为一个原子结果发布，同一视频三条业务路径共用。
CREATE TABLE IF NOT EXISTS media_timelines (
 media_id BIGINT PRIMARY KEY,
 timeline JSON NOT NULL,
 FOREIGN KEY (media_id) REFERENCES media_files(id) ON DELETE CASCADE
) DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS edit_drafts (
 media_id BIGINT PRIMARY KEY,
 revision BIGINT NOT NULL,
 draft JSON NOT NULL,
 FOREIGN KEY (media_id) REFERENCES media_files(id) ON DELETE CASCADE
) DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS media_exports (
 id CHAR(32) PRIMARY KEY,
 media_id BIGINT NOT NULL,
 revision BIGINT NOT NULL,
 plan JSON NOT NULL,
 status VARCHAR(20) NOT NULL,
 progress INT NOT NULL DEFAULT 0,
 UNIQUE (media_id,revision),
 FOREIGN KEY (media_id) REFERENCES media_files(id) ON DELETE CASCADE
) DEFAULT CHARSET=utf8mb4;
