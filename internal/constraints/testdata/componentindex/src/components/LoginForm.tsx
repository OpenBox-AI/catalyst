interface LoginFormProps {
  onSubmit(values: { email: string }): void;
  error?: string;
}

const LoginForm = ({ onSubmit, error }: LoginFormProps) => {
  const label = "a < b and <NotATag in a string";
  return (
    <form onSubmit={() => onSubmit({ email: "" })}>
      <Button label="Sign in" />
      {error ? <p>{error}</p> : null}
    </form>
  );
};

const Unexported = () => <div />;

export default LoginForm;
export { LoginForm as SignInForm };
