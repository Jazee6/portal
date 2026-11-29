// Controller 网页实现的协议版本。须与 Host 的 host/cmd/portal 中的 protocol 同步修改。
export const PROTOCOL_MAJOR = 1;
export const PROTOCOL_MINOR = 0;

// 网页兼容最近两个 major。
export const PROTOCOL_MIN_MAJOR = Math.max(1, PROTOCOL_MAJOR - 1);
